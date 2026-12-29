import { Readable } from "node:stream";
import { getHeapStatistics } from "node:v8";
import { createBrotliDecompress, createGunzip, createInflate, createInflateRaw } from "node:zlib";
import { ProxyError } from "@/app/v1/_lib/proxy/errors";
import {
  MAX_COMPRESSED_REQUEST_BYTES,
  MAX_CONTENT_ENCODING_LAYERS,
  MAX_DECOMPRESSED_REQUEST_BYTES,
  parseContentEncoding,
} from "@/app/v1/_lib/proxy/request-body-codec";
import { getMemoryGovernor, LocalCapacityError, type MemoryLease } from "@/lib/memory/governor";
import { attachRequestMemory } from "@/lib/memory/request-lifetime";
import { zstdDecoder } from "@/lib/zstd-stream";
import { AllocationEstimate } from "./allocation-estimate";
import { ByteStore, STORE_SCRATCH_BYTES } from "./byte-store";

const supported = new Set(["gzip", "x-gzip", "br", "deflate", "zstd"]);
const allocations = new FinalizationRegistry<MemoryLease>((lease) => lease.release());

/** HTTP 租约随响应和后台消费者结束归还；独立调用方保留 GC 兜底。 */
export function retainRequestMemory(owner: object, lease: MemoryLease): void {
  if (!attachRequestMemory(lease)) allocations.register(owner, lease);
}

function checkMaterializationCapacity(bytes: number) {
  if (!getMemoryGovernor().enabled) return;
  const heap = getHeapStatistics();
  if (bytes > (heap.heap_size_limit - heap.used_heap_size) * 0.5) {
    throw new LocalCapacityError();
  }
}

// The gateway already owns an immutable, decoded spool. Read straight into
// the final buffer, without making a second temporary file in the same quota.
export async function loadStoredBody(
  source: AsyncIterable<Uint8Array>,
  length: number,
  signal?: AbortSignal | null
): ReturnType<typeof loadRequestBody> {
  if (!Number.isSafeInteger(length) || length < 0) throw new Error("Invalid stored body length");
  const governor = getMemoryGovernor();
  const started = performance.now();
  const initial = AllocationEstimate.baseCapacity(length);
  const lease = await governor.acquire(
    initial + STORE_SCRATCH_BYTES,
    signal ?? undefined,
    20_000,
    "body_materialize"
  );
  try {
    checkMaterializationCapacity(initial);
    const bytes = new Uint8Array(length);
    const estimate = new AllocationEstimate();
    let offset = 0;
    for await (const chunk of source) {
      signal?.throwIfAborted();
      bytes.set(chunk, offset);
      estimate.feed(chunk);
      offset += chunk.byteLength;
    }
    signal?.throwIfAborted();
    if (offset !== length) throw new Error("Truncated stored body");
    // Dense JSON may need additional credits for the parsed object graph.
    // Never wait in the admission queue while holding a partially funded body.
    if (estimate.capacityBytes > lease.reservedBytes) {
      checkMaterializationCapacity(estimate.capacityBytes);
      const granted = lease.tryGrowAsync
        ? await lease.tryGrowAsync(
            estimate.capacityBytes,
            signal ?? undefined,
            Math.max(0, 20_000 - (performance.now() - started))
          )
        : lease.tryGrow(estimate.capacityBytes);
      if (!granted) throw new LocalCapacityError();
    }
    lease.shrinkTo(estimate.capacityBytes);
    governor.observe("body_materialize", performance.now() - started, length);
    return {
      buffer: bytes.buffer,
      originalByteLength: length,
      encoding: null,
      lease,
      retainedBytes: estimate.retainedBytes,
    };
  } catch (error) {
    lease.release();
    throw error;
  }
}

/** 入站流只有一个消费者；大正文可重读落盘，解压逐块校验输出上限。 */
export async function loadRequestBody(
  request: Request,
  decode = true
): Promise<{
  buffer: ArrayBuffer;
  originalByteLength: number;
  encoding: string | null;
  lease: MemoryLease;
  /** 调用方完成解析后应把 lease 收缩到该值。 */
  retainedBytes: number;
}> {
  const governor = getMemoryGovernor();
  const started = performance.now();
  const remaining = () => Math.max(0, 20000 - (performance.now() - started));
  const encodings = decode ? parseContentEncoding(request.headers.get("content-encoding")) : [];
  const compressed = encodings.length === 1 && supported.has(encodings[0]);
  // Reserve both decoder phases atomically so compressed requests cannot each
  // retain raw scratch while waiting for another request's decoder scratch.
  const rawLease = await governor.acquire(
    STORE_SCRATCH_BYTES * (compressed ? 2 : 1),
    request.signal,
    remaining(),
    "body_read"
  );
  let decodedLease: MemoryLease | null = null;
  let materializedLease: MemoryLease | null = null;
  const raw = new ByteStore(rawLease, { signal: request.signal });
  let decoded: ByteStore | null = null;
  let originalByteLength = 0;
  let estimate = new AllocationEstimate();
  try {
    if (compressed) {
      // There is no async boundary between returning this portion and taking it
      // as an independent lease, so no competing request can claim it.
      rawLease.shrinkTo(STORE_SCRATCH_BYTES);
      decodedLease = governor.tryLease(STORE_SCRATCH_BYTES, "body_decode");
      if (!decodedLease) throw new LocalCapacityError();
    }
    const reader = request.body?.getReader();
    const readStarted = performance.now();
    if (reader) {
      const onAbort = () => {
        void reader.cancel(request.signal.reason).catch(() => undefined);
      };
      request.signal.addEventListener("abort", onAbort, { once: true });
      try {
        while (true) {
          if (request.signal.aborted) throw request.signal.reason;
          const { done, value } = await reader.read();
          if (request.signal.aborted) throw request.signal.reason;
          if (done) break;
          originalByteLength += value.byteLength;
          if (encodings.length > MAX_CONTENT_ENCODING_LAYERS)
            throw new ProxyError(
              `Too many content-encoding layers (${encodings.length}); at most ${MAX_CONTENT_ENCODING_LAYERS} are allowed.`,
              400
            );
          if (compressed && originalByteLength > MAX_COMPRESSED_REQUEST_BYTES)
            throw new ProxyError(
              `Compressed request body exceeds the maximum allowed size (${MAX_COMPRESSED_REQUEST_BYTES} bytes).`,
              413
            );
          await raw.append(value);
          estimate.feed(value);
        }
      } catch (error) {
        void reader.cancel(error).catch(() => undefined);
        throw error;
      } finally {
        request.signal.removeEventListener("abort", onAbort);
        reader.releaseLock();
      }
    }
    governor.observe("body_read", performance.now() - readStarted, originalByteLength);
    const decodeStarted = performance.now();
    let source = raw;
    let encoding: string | null = null;
    if (compressed && originalByteLength > 0 && decodedLease) {
      const run = async (rawDeflate: boolean) => {
        estimate = new AllocationEstimate();
        decoded = new ByteStore(decodedLease!, { signal: request.signal });
        const options = { chunkSize: 64 * 1024 };
        const decoder =
          encodings[0] === "zstd"
            ? zstdDecoder(options)
            : encodings[0] === "br"
              ? createBrotliDecompress(options)
              : encodings[0] === "deflate"
                ? rawDeflate
                  ? createInflateRaw(options)
                  : createInflate(options)
                : createGunzip(options);
        const input = Readable.fromWeb(raw.stream() as import("node:stream/web").ReadableStream);
        const onAbort = () => decoder.destroy(new Error("Request aborted"));
        request.signal.addEventListener("abort", onAbort, { once: true });
        input.on("error", (error) => decoder.destroy(error));
        input.pipe(decoder);
        let size = 0;
        try {
          for await (const chunk of decoder) {
            if (request.signal.aborted) throw request.signal.reason;
            size += chunk.byteLength;
            if (size > MAX_DECOMPRESSED_REQUEST_BYTES)
              throw new ProxyError(
                `Request body exceeds the maximum decompressed size (${MAX_DECOMPRESSED_REQUEST_BYTES} bytes).`,
                413
              );
            await decoded.append(chunk);
            estimate.feed(chunk);
          }
        } finally {
          request.signal.removeEventListener("abort", onAbort);
          input.destroy();
          decoder.destroy();
        }
      };
      try {
        await run(false);
      } catch (error) {
        if (
          encodings[0] === "deflate" &&
          (error as NodeJS.ErrnoException)?.code === "Z_DATA_ERROR"
        ) {
          await (decoded as ByteStore | null)?.dispose();
          decodedLease.shrinkTo(STORE_SCRATCH_BYTES);
          try {
            await run(true);
          } catch (fallback) {
            if ((fallback as NodeJS.ErrnoException)?.code?.startsWith("Z_"))
              throw new ProxyError("Failed to decode 'deflate' request body", 400);
            throw fallback;
          }
        } else {
          if (
            /^(Z_|ZSTD_|ERR__ERROR_|ERR_BROTLI_|ERR_PADDING_)/.test(
              (error as NodeJS.ErrnoException)?.code ?? ""
            )
          )
            throw new ProxyError(`Failed to decode '${encodings[0]}' request body`, 400);
          throw error;
        }
      }
      source = decoded!;
      encoding = encodings[0];
      await raw.dispose(() => rawLease.release());
    }
    governor.observe("body_decode", performance.now() - decodeStarted, source.byteLength);
    const materializeStarted = performance.now();
    // 完整过滤、重写仍需要对象。其短期物化由独立租约约束，不给每个小请求预占 100 MiB。
    materializedLease = governor.tryLease(estimate.capacityBytes, "body_materialize");
    if (!materializedLease) {
      await source.releaseMemoryForAdmission();
      // The parked store holds no memory while queued. Its next disk read has
      // scratch reserved together with the entire materialization working set.
      materializedLease = await governor.acquire(
        estimate.capacityBytes + STORE_SCRATCH_BYTES,
        request.signal,
        remaining(),
        "body_materialize"
      );
      // Return scratch to the store's independent owner before starting I/O.
      // A timed-out read can outlive materialization and must keep its scratch
      // until the kernel operation and store cleanup actually settle.
      materializedLease.shrinkTo(estimate.capacityBytes);
      source.restoreMemoryAfterAdmission();
    }
    checkMaterializationCapacity(estimate.capacityBytes);
    const buffer = await source.arrayBuffer();
    materializedLease.shrinkTo(estimate.capacityBytes);
    governor.observe("body_materialize", performance.now() - materializeStarted, source.byteLength);
    const lease = materializedLease;
    materializedLease = null;
    return { buffer, encoding, originalByteLength, lease, retainedBytes: estimate.retainedBytes };
  } finally {
    await Promise.allSettled([
      raw.dispose(() => rawLease.release()),
      (decoded as ByteStore | null)?.dispose(() => decodedLease?.release()),
    ]);
    if (!decoded) decodedLease?.release();
    materializedLease?.release();
  }
}
