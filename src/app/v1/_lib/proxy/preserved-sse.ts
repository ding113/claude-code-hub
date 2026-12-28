import { Transform } from "node:stream";
import { getMemoryGovernor, LocalCapacityError } from "@/lib/memory/governor";
import { attachRequestMemory } from "@/lib/memory/request-lifetime";
import {
  type ContentCoding,
  encodingPreferences,
  notAcceptableEncoding,
  REPRESENTATION_HEADERS,
  varyOnAcceptEncoding,
} from "./response-compression";

// 只跟随实际被选中的响应，避免重试或切换供应商时混入上一次的字节。
const originals = new WeakMap<Response, PreservedSse>();

export function transferOriginal(source: Response, wrapped: Response): Response {
  const original = originals.get(source);
  if (original) {
    originals.delete(source);
    originals.set(wrapped, original);
  }
  return wrapped;
}

export function takeOriginal(response: Response) {
  const original = originals.get(response);
  originals.delete(response);
  return original;
}

// Node 直连或经代理接收禁止转换的 SSE。门控需要先读取解压后的首帧，
// 其间保留有预算的原始前缀。提交以后由客户端的 pull 控制下一次读取。
export class PreservedSse {
  private lease = getMemoryGovernor().tryLease(0, "gate");
  private buffered = 0;
  private pending?: () => void;
  private reader?: ReadableStreamDefaultReader<Uint8Array>;
  private canceled = false;
  private controller!: ReadableStreamDefaultController<Uint8Array>;
  private readonly wire = new ReadableStream<Uint8Array>({
    start: (controller) => {
      this.controller = controller;
    },
    pull: () => {
      if (this.reader) this.release();
    },
    cancel: (reason) => {
      this.canceled = true;
      this.release();
      return this.reader?.cancel(reason);
    },
  });

  readonly tap = new Transform({
    transform: (chunk: Buffer, _, done) => {
      if (this.canceled) return done(null, chunk);
      if (!this.reader) {
        this.buffered += chunk.length + 64;
        if (this.buffered > this.limit || !this.lease?.tryGrow(this.buffered)) {
          return done(new LocalCapacityError());
        }
      }
      this.controller.enqueue(chunk);
      if (this.reader && (this.controller.desiredSize ?? 0) <= 0) {
        this.pending = () => done(null, chunk);
      } else {
        done(null, chunk);
      }
    },
  });

  constructor(
    private readonly coding: ContentCoding,
    private readonly originalHeaders: Headers,
    private readonly limit: number
  ) {
    if (this.lease) attachRequestMemory(this.lease);
    this.tap.once("error", (err) => {
      this.controller.error(err);
      this.release();
    });
  }

  bind(response: Response) {
    originals.set(response, this);
  }

  private release() {
    this.lease?.release();
    this.lease = null;
    const resume = this.pending;
    this.pending = undefined;
    resume?.();
  }

  deliver(request: Request, observed: Response): Response {
    const preferences = encodingPreferences(request.headers.get("accept-encoding"));
    this.reader = observed.body!.getReader();
    if (!preferences[this.coding]) {
      void this.wire.cancel().catch(() => {});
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
    void this.drain(this.reader);
    return new Response(this.wire, { status: observed.status, headers });
  }

  private async drain(reader: ReadableStreamDefaultReader<Uint8Array>) {
    try {
      while (!(await reader.read()).done) {
        // 计费、回放和协议检查复用原响应处理器，客户端只收到压缩流。
      }
      if (!this.canceled) this.controller.close();
    } catch (error) {
      this.controller.error(error);
    } finally {
      this.release();
      reader.releaseLock();
    }
  }
}
