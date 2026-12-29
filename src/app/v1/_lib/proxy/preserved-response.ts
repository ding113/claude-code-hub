import { Transform } from "node:stream";
import { getMemoryGovernor, LocalCapacityError } from "@/lib/memory/governor";
import { attachRequestMemory } from "@/lib/memory/request-lifetime";
import { PENDING_CHUNK_DEADLINE_MS } from "./demand-driven-response-pump";
import {
  type ContentCoding,
  ENCODING_REJECTED,
  encodingPreferences,
  notAcceptableEncoding,
  REPRESENTATION_HEADERS,
  varyOnAcceptEncoding,
} from "./response-compression";

// 并发尝试可能共享父会话，编码信息必须跟随响应，直到选定胜者。
interface ResponseEncoding {
  decoded?: { original?: PreservedResponse };
  confirmUploadEncoding?: () => void;
  confirmStreamEncoding?: () => void;
}

const encodings = new WeakMap<Response, ResponseEncoding>();

export function getResponseEncoding(response: Response) {
  return encodings.get(response);
}

export function bindResponseEncoding(response: Response, state: ResponseEncoding) {
  const existing = encodings.get(response);
  if (existing) Object.assign(existing, state);
  else encodings.set(response, state);
}

export function bindDecodedResponse(response: Response, original?: PreservedResponse) {
  bindResponseEncoding(response, { decoded: { original } });
}

export function transferResponseEncoding(source: Response, wrapped: Response): Response {
  const state = encodings.get(source);
  if (state) {
    encodings.delete(source);
    encodings.set(wrapped, state);
  }
  return wrapped;
}

export function takeDecodedResponse(response: Response) {
  const state = encodings.get(response);
  encodings.delete(response);
  return state?.decoded;
}

export function takeOriginal(response: Response) {
  return takeDecodedResponse(response)?.original;
}

const PREFIX_CHUNK_OVERHEAD = 64;

// Node 直连或经代理接收禁止转换的 SSE 或 JSON。响应检查需要先读取解压后的正文，
// 其间保留有预算的原始前缀。提交以后由客户端的 pull 控制下一次读取。
export class PreservedResponse {
  onClientProgress?: () => void;
  private lease = getMemoryGovernor().tryLease(0, "gate");
  private buffered = 0;
  private prefix: (Buffer | undefined)[] = [];
  private nextPrefix = 0;
  private pending?: () => void;
  private clientDeadline?: NodeJS.Timeout;
  private reader?: ReadableStreamDefaultReader<Uint8Array>;
  private canceled = false;
  private finished = false;
  private failure?: Error;
  private pausedAt?: number;
  private pausedMs = 0;
  private controller!: ReadableStreamDefaultController<Uint8Array>;
  private readonly wire = new ReadableStream<Uint8Array>({
    start: (controller) => {
      this.controller = controller;
    },
    pull: () => {
      if (!this.reader) return;
      this.onClientProgress?.();
      if (this.sendPrefixChunk()) return;
      // 队列清空才归还最后一块的额度。close() 本身不会丢弃仍未被读走的块。
      if (this.finished) this.controller.close();
      this.release();
    },
    cancel: (reason) => {
      this.canceled = true;
      this.release();
      if (!this.finished) return this.reader?.cancel(reason);
    },
  });

  readonly tap = new Transform({
    transform: (chunk: Buffer, _, done) => {
      if (this.canceled || this.finished) return done(null, chunk);
      if (!this.reader) {
        this.buffered += chunk.length + PREFIX_CHUNK_OVERHEAD;
        if (this.buffered > this.limit || !this.lease?.tryGrow(this.buffered)) {
          this.failure = new LocalCapacityError();
          return done(this.failure);
        }
      }
      if (!this.reader || this.prefix.length) this.prefix.push(chunk);
      else this.controller.enqueue(chunk);
      if (this.reader && (this.prefix.length || (this.controller.desiredSize ?? 0) <= 0)) {
        this.pausedAt = performance.now();
        this.timeout?.pauseResponseTimeout?.();
        this.onClientProgress?.();
        this.pending = () => done(null, chunk);
        if (!this.prefix.length) this.watchClient();
      } else {
        done(null, chunk);
      }
    },
  });

  constructor(
    private readonly coding: ContentCoding,
    private readonly originalHeaders: Headers,
    private readonly limit: number,
    private readonly timeout?: {
      pauseResponseTimeout?: () => void;
      resumeResponseTimeout?: () => void;
    }
  ) {
    if (this.lease) attachRequestMemory(this.lease);
    this.tap.once("error", (err) => this.detach(err));
  }

  bind(response: Response) {
    bindDecodedResponse(response, this);
  }

  // 模拟流式只使用解码后的 JSON，无需等待客户端消费原始帧。
  discardWire() {
    void this.wire.cancel().catch(() => {});
  }

  // Web 队列只放一个块，让每次读取都触发 pull，按最后一次消费时间刷新停读期限。
  private sendPrefixChunk() {
    const chunk = this.prefix[this.nextPrefix];
    if (!chunk) return false;
    // 下一次 pull 才说明前一块已被读走。按下标清除引用，避免逐块移动整个数组。
    if (this.nextPrefix > 0) {
      const previous = this.nextPrefix - 1;
      this.buffered -= this.prefix[previous]!.length + PREFIX_CHUNK_OVERHEAD;
      this.prefix[previous] = undefined;
      this.lease?.shrinkTo(this.buffered);
    }
    this.nextPrefix++;
    this.controller.enqueue(chunk);
    this.watchClient();
    return true;
  }

  private watchClient() {
    if (this.clientDeadline) {
      this.clientDeadline.refresh();
      return;
    }
    this.clientDeadline = setTimeout(() => {
      this.clientDeadline = undefined;
      const error = new DOMException("Client stopped reading the encoded response", "AbortError");
      this.detach(error);
      if (!this.finished) void this.reader?.cancel(error).catch(() => {});
    }, PENDING_CHUNK_DEADLINE_MS);
    this.clientDeadline.unref();
  }

  private release() {
    this.prefix.length = 0;
    this.nextPrefix = 0;
    this.buffered = 0;
    if (this.clientDeadline) {
      clearTimeout(this.clientDeadline);
      this.clientDeadline = undefined;
    }
    this.lease?.release();
    this.lease = null;
    const resume = this.pending;
    this.pending = undefined;
    if (this.pausedAt !== undefined) {
      this.pausedMs += performance.now() - this.pausedAt;
      this.pausedAt = undefined;
      this.timeout?.resumeResponseTimeout?.();
    }
    resume?.();
  }

  private detach(error: unknown) {
    // 客户端断开后，原始流不再接收字节。先标记再恢复读取，供计费继续引流。
    this.canceled = true;
    this.controller.error(error);
    this.release();
  }

  readClock() {
    return (this.pausedAt ?? performance.now()) - this.pausedMs;
  }

  rejects(request: Request): boolean {
    const accept = request.headers.get("accept-encoding");
    return accept !== null && !encodingPreferences(accept)[this.coding];
  }

  deliver(request: Request, observed: Response, rejected = this.rejects(request)): Response {
    if (this.failure || rejected) {
      // wire 可能已因额度不足进入错误态，不能依赖其 cancel 回调释放计费分支。
      void observed.body?.cancel(this.failure ?? ENCODING_REJECTED).catch(() => {});
      this.discardWire();
      if (this.failure) throw this.failure;
      return notAcceptableEncoding();
    }
    const headers = new Headers(observed.headers);
    headers.delete("content-length");
    headers.set("content-encoding", this.coding);
    for (const name of REPRESENTATION_HEADERS) {
      const value = this.originalHeaders.get(name);
      if (value !== null) headers.set(name, value);
    }
    varyOnAcceptEncoding(headers);
    this.reader = observed.body!.getReader();
    this.sendPrefixChunk();
    void this.drain(this.reader);
    return new Response(this.wire, { status: observed.status, headers });
  }

  private async drain(reader: ReadableStreamDefaultReader<Uint8Array>) {
    try {
      while (!(await reader.read()).done) {
        // 计费、回放和协议检查复用原响应处理器，客户端只收到压缩流。
      }
      this.finished = true;
      if (
        !this.canceled &&
        this.nextPrefix === this.prefix.length &&
        this.controller.desiredSize === 1
      ) {
        this.controller.close();
        this.release();
      }
    } catch (error) {
      this.detach(error);
    } finally {
      reader.releaseLock();
    }
  }
}

// 沿用原有的空闲超时。只有保留原始流时才需要扣除客户端背压耗时。
export function watchStreamIdle(onIdle: () => void, ms: number, original?: PreservedResponse) {
  if (!original) return setTimeout(onIdle, ms);
  const deadline = original.readClock() + ms;
  let timer = setTimeout(check, ms);
  function check() {
    const remaining = deadline - original!.readClock();
    if (remaining > 0) timer = setTimeout(check, Math.ceil(remaining));
    else onIdle();
  }
  return () => clearTimeout(timer);
}
