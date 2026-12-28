import { type IncomingMessage, request } from "node:http";
import { LocalCapacityError } from "@/lib/memory/governor";
import type { ResponseFixerConfig } from "@/types/system-config";
import type { FingerprintChain } from "./affinity/fingerprint";
import { bindClientAbortListener } from "./client-abort-listener";
import {
  type ContentCoding,
  encodingPreferences,
  gatewayEncoding,
  hasNoTransform,
  notAcceptableEncoding,
  prepareClientEncoding,
  STREAM_CODING_HEADER,
  varyOnAcceptEncoding,
} from "./response-compression";
import type { ProxyRequestPayload } from "./session";

export const ROUTING_BODY_HEADER = "x-cch-routing-body";

export interface CoreInspection {
  artifact?: Record<string, unknown>;
  message?: Record<string, unknown>;
  bytes: number;
  wireBytes: number;
  messagesHash: string;
  codexHash: string;
  messagesLength: number;
  fingerprint: FingerprintChain | null;
  probe: boolean;
  warmup: boolean;
  compaction: boolean;
}

export interface CoreBody extends Omit<CoreInspection, "message"> {
  id: string;
  keys: string[];
}

// Only the co-packaged Go process opens this socket. There's deliberately
// no host, port or URL to which a client can direct the control traffic.
export function routingSocket(): string | undefined {
  return process.env.CCH_ROUTING_SOCKET;
}

export function callRoutingCore(
  path: string,
  data: unknown,
  signal?: AbortSignal | null,
  wire?: string | Uint8Array | null
): Promise<IncomingMessage> {
  const socketPath = routingSocket();
  if (!socketPath) throw new Error("Routing socket not configured");
  const payload = Buffer.from(JSON.stringify(data));
  const size = typeof wire === "string" ? Buffer.byteLength(wire) : (wire?.byteLength ?? 0);
  return new Promise((resolve, reject) => {
    const req = request(
      {
        socketPath,
        path,
        method: "POST",
        signal: signal ?? undefined,
        headers: {
          "content-type": "application/json",
          "content-length": payload.length + size,
          "x-cch-metadata-bytes": payload.length,
        },
      },
      resolve
    );
    req.once("error", reject);
    req.write(payload);
    req.end(wire ?? undefined);
  });
}

export async function routingResult<T>(
  path: string,
  data: unknown,
  signal?: AbortSignal | null
): Promise<T> {
  const reply = await callRoutingCore(path, data, signal);
  if (reply.statusCode !== 200) {
    reply.resume();
    throw new Error(`Routing core failed (${reply.statusCode})`);
  }
  let body = "";
  reply.setEncoding("utf8");
  for await (const chunk of reply) body += chunk;
  return JSON.parse(body) as T;
}

// Only return small, editable fields to Go. The empty arrays in a projection
// signal the input format and must never overwrite real conversation history.
export function bodyReference(body: CoreBody, message: Record<string, unknown>) {
  const { input: _input, contents: _contents, ...replace } = message;
  return { id: body.id, replace, delete: body.keys.filter((key) => !Object.hasOwn(message, key)) };
}

// For snapshot consumers only. Reapply the same policy edits as the real
// outgoing request, without ever putting redacted strings into that request.
export function snapshotBody(body: CoreBody | undefined, message: Record<string, unknown>) {
  if (!body?.artifact) return message;
  const changes = bodyReference(body, message);
  const artifact = { ...body.artifact, ...changes.replace };
  for (const key of changes.delete) delete artifact[key];
  return artifact;
}

export async function originalBody(id: string, signal?: AbortSignal | null) {
  const { loadStoredBody } = await import("@/lib/body-store/request-body-store");
  const reply = await callRoutingCore("/body", { id }, signal);
  try {
    if (reply.statusCode !== 200) throw new Error("Routing body is no longer available");
    const loaded = await loadStoredBody(reply, Number(reply.headers["content-length"]), signal);
    loaded.originalByteLength = Number(
      reply.headers["x-cch-wire-bytes"] ?? loaded.originalByteLength
    );
    return loaded;
  } finally {
    // Admission may fail before an iterator is attached. Close the private
    // request in that case so a blocked Go writer releases the body reference.
    if (!reply.complete) reply.destroy();
  }
}

// A body-dependent override must see the original message plus any edits
// made by earlier guards. Only the affected attempt becomes materialized.
export async function expandBody(payload: ProxyRequestPayload, signal?: AbortSignal | null) {
  const body = payload.coreBody;
  if (!body) return;
  const { retainRequestMemory } = await import("@/lib/body-store/request-body-store");
  const loaded = await originalBody(body.id, signal);
  retainRequestMemory(payload, loaded.lease);
  const message = JSON.parse(new TextDecoder().decode(loaded.buffer)) as Record<string, unknown>;
  const changes = bodyReference(body, payload.message);
  for (const key of changes.delete) delete message[key];
  Object.assign(message, changes.replace);
  payload.message = message;
  loaded.lease.shrinkTo(loaded.retainedBytes);
  payload.buffer = loaded.buffer;
  payload.coreBody = undefined;
}

export async function forwardWithCore(
  url: string,
  init: RequestInit & { preserveUnderscores?: boolean },
  headers: Record<string, string>,
  http2: boolean,
  body?: CoreBody,
  raw = false,
  stream?: {
    owner: string;
    format: string;
    fixer: ResponseFixerConfig | null;
    idleTimeoutMs: number;
  },
  uploadEncoding?: ContentCoding | null
) {
  const wire = init.body;
  const data =
    typeof wire === "string" || wire == null
      ? wire
      : wire instanceof ArrayBuffer
        ? new Uint8Array(wire)
        : ArrayBuffer.isView(wire)
          ? new Uint8Array(wire.buffer, wire.byteOffset, wire.byteLength)
          : null;
  if (wire != null && data == null) throw new Error("Unsupported routing body");
  const reference = body
    ? {
        ...bodyReference(body, raw ? {} : JSON.parse(String(wire))),
        preserveUnderscores: init.preserveUnderscores,
      }
    : undefined;
  const response = await callRoutingCore(
    "/forward",
    {
      url,
      method: init.method,
      headers,
      http2,
      body: reference,
      raw,
      stream,
      uploadEncoding: uploadEncoding && gatewayEncoding(uploadEncoding),
    },
    init.signal,
    reference ? null : data
  );
  const code = response.headers["x-cch-routing-transport-error"];
  if (code || !response.statusCode) {
    response.resume();
    throw Object.assign(new Error("Upstream transport error"), { code });
  }
  return { statusCode: response.statusCode, headers: response.headers, body: response };
}

// Check after the pump has consumed all buffered bytes. A provider timeout
// truncates the public response but the private meter gets an HTTP trailer.
export function checkCoreStreamEnd(source: IncomingMessage): void {
  if (source.trailers["x-cch-routing-transport-error"] === "streaming_idle") {
    const error = new Error("streaming_idle");
    error.name = "AbortError";
    throw error;
  }
}

const STREAM_HEADER = "x-cch-routing-stream";
const AUDIT_TRAILER = "x-cch-routing-audit";

interface CoreStream {
  id: string;
  observations: IncomingMessage;
  client?: AbortSignal | null;
}

// The upstream can only be committed once, after policy has accepted the
// prefix. Keep the handle off Fetch headers, provider logs and Redis.
const streams = new WeakMap<Response, CoreStream>();

export function gateResponse(
  source: IncomingMessage,
  response: ResponseInit,
  signal?: AbortSignal | null,
  client?: AbortSignal | null
): Response | null {
  const id = source.headers[STREAM_HEADER];
  if (typeof id !== "string") return null;
  const aborted = new AbortController();
  source.once("close", () => aborted.abort());
  // Until the gate accepts the response, a disconnect must interrupt even
  // a blocked read. Afterwards only policy may cancel the metering copy.
  const gateSignal = AbortSignal.any(
    [signal, client, aborted.signal].filter((s): s is AbortSignal => s != null)
  );
  const prefix = new ReadableStream<Uint8Array>(
    {
      async pull(controller) {
        try {
          const reply = await callRoutingCore("/read", { id }, gateSignal);
          if (reply.statusCode === 204) {
            reply.resume();
            controller.close();
            return;
          }
          if (reply.statusCode !== 200) {
            reply.resume();
            if (reply.statusCode === 429) throw new LocalCapacityError();
            throw new Error("Stream closed before commitment");
          }
          const chunks: Buffer[] = [];
          for await (const part of reply) chunks.push(part);
          controller.enqueue(chunks.length === 1 ? chunks[0] : Buffer.concat(chunks));
        } catch (err) {
          source.destroy();
          throw err;
        }
      },
      cancel() {
        source.destroy();
      },
    },
    { highWaterMark: 0 }
  );
  const result = new Response(prefix, response);
  streams.set(result, { id, observations: source, client });
  return result;
}

// At EOF the prefix reader is already closed, so cancel() cannot
// release the parked upstream. Only reject it after the gate decides.
export function rejectCoreStream(response: Response): void {
  const relay = streams.get(response);
  if (!relay) return;
  streams.delete(response);
  relay.observations.destroy();
}

export function isCoreStream(response: Response): boolean {
  return streams.has(response);
}

export function isControlHeader(name: string): boolean {
  return (
    name === STREAM_HEADER ||
    name === STREAM_CODING_HEADER ||
    name === AUDIT_TRAILER ||
    name === "trailer"
  );
}

// The one-byte marker flushes response headers through Next immediately.
// Go consumes it and delivers the fixed SSE directly to the client. Draining
// the accounting branch keeps the existing meter, snapshots, replay and
// terminal writes alive. Cancel this branch only on a real disconnect.
export async function handoffStream(
  response: Response,
  observe: (source: IncomingMessage) => Promise<Response>,
  audit: (value: string) => void,
  request?: Request
): Promise<Response> {
  const relay = streams.get(response);
  if (!relay) throw new Error("Stream not owned by gateway");
  streams.delete(response);
  const { id, observations, client } = relay;
  observations.once("end", () => {
    const setting = observations.trailers[AUDIT_TRAILER];
    if (typeof setting === "string") audit(setting);
  });
  try {
    const observed = await observe(observations);
    const headers = new Headers(observed.headers);
    headers.delete("content-length");
    // 计费分支读取明文。禁止转换的已编码 SSE 只能按原编码直发。
    const original = observations.headers[STREAM_CODING_HEADER];
    const accept = request?.headers.get("accept-encoding") ?? null;
    const preferences = encodingPreferences(accept);
    const preserved = original === "gzip" || original === "zstd";
    const coding = preserved
      ? accept === null || preferences[original] > 0
        ? original
        : null
      : request && prepareClientEncoding(request, observed, headers, preferences.coding);
    if (!coding && (preserved || !preferences.identity)) {
      observations.destroy();
      void observed.body?.cancel().catch(() => {});
      return notAcceptableEncoding();
    }
    if (preserved) varyOnAcceptEncoding(headers);
    if (coding) headers.set(STREAM_CODING_HEADER, preserved ? coding : gatewayEncoding(coding));
    const reader = observed.body!.getReader();
    // An abort after gate acceptance can prevent Next's headers from ever
    // reaching Go. Claim the parked stream for the meter in that case.
    // The first observation proves it was already claimed by one path.
    const unbind = bindClientAbortListener(client, () => {
      if (observations.destroyed || observations.readableDidRead) return;
      void callRoutingCore("/detach", { id }).then(
        (reply) => reply.resume(),
        () => observations.destroy()
      );
    });
    observations.once("close", unbind);
    const control = new ReadableStream<Uint8Array>({
      start(controller) {
        controller.enqueue(new Uint8Array([1]));
      },
      async pull(controller) {
        while (!(await reader.read()).done) {
          // The response handler already observed the bytes.
        }
        controller.close();
      },
      cancel(reason) {
        return reader.cancel(reason);
      },
    });
    if (!hasNoTransform(headers)) {
      headers.append("cache-control", "no-transform");
    }
    headers.set(STREAM_HEADER, id);
    return new Response(control, { status: observed.status, headers });
  } catch (err) {
    observations.destroy();
    throw err;
  }
}
