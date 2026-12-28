import { pipeline, Readable } from "node:stream";
import { constants, createGzip, createZstdCompress } from "node:zlib";
import { encodingTarget } from "../../../../../server-lib/response-encoding";
import { isJsonResponseContentType } from "./response-content-type";
import { zstdLevel } from "./zstd-level";

export type ContentCoding = "zstd" | "gzip";
export const ACCEPT_ENCODINGS = "zstd, gzip";

// 只在内部控制通道携带等级，HTTP Content-Encoding 始终为标准编码名。
export function gatewayEncoding(coding: ContentCoding) {
  return coding === "zstd" ? `zstd;level=${zstdLevel()}` : coding;
}

export function createEncoder(coding: ContentCoding, sse = false) {
  if (coding === "gzip") {
    return createGzip({
      level: constants.Z_BEST_SPEED,
      flush: sse ? constants.Z_SYNC_FLUSH : constants.Z_NO_FLUSH,
    });
  }
  const level = zstdLevel();
  // Node 将 -1 留作「未设置」。libzstd 负级别共用 fast 参数表，
  // 唯一差异是 targetLength = -level，显式设为 1 才能得到真正的 -1 级。
  return createZstdCompress({
    params: {
      [constants.ZSTD_c_compressionLevel]: level === -1 ? -2 : level,
      ...(level === -1 && { [constants.ZSTD_c_targetLength]: 1 }),
      [constants.ZSTD_c_windowLog]: 17,
    },
    flush: sse ? constants.ZSTD_e_flush : constants.ZSTD_e_continue,
  });
}

function isSse(headers: Headers) {
  return /^text\/event-stream\s*(?:;|$)/i.test(headers.get("content-type") ?? "");
}

// 不从 UA 推断能力。显式权重优先于通配符，等权时优先 zstd。
export function negotiateEncoding(value: string | null): ContentCoding | null {
  if (!value) return null;
  const weights = new Map<string, number>();
  for (const entry of value.toLowerCase().split(",")) {
    const [name, ...params] = entry.trim().split(/\s*;\s*/);
    const quality = /^q\s*=\s*(0(?:\.\d{0,3})?|1(?:\.0{0,3})?)$/.exec(params.join(";"));
    weights.set(name, params.length ? Number(quality?.[1] ?? 0) : 1);
  }
  const wildcard = weights.get("*") ?? 0;
  const zstd = weights.get("zstd") ?? wildcard;
  const gzip = weights.get("gzip") ?? wildcard;
  const best = Math.max(zstd, gzip);
  if (!best || best < (weights.get("identity") ?? 0)) return null;
  return zstd >= gzip ? "zstd" : "gzip";
}

export function hasNoTransform(headers: Headers): boolean {
  return !!headers
    .get("cache-control")
    ?.split(",")
    .some((directive) => directive.trim().toLowerCase() === "no-transform");
}

// 普通响应和 Go 直发的 SSE 必须使用同一协商结果。只改客户端副本的头。
export function prepareClientEncoding(
  request: Request,
  response: Response,
  headers: Headers
): ContentCoding | null {
  if (
    !response.body ||
    request.method === "HEAD" ||
    request.headers.has("range") ||
    response.status === 206 ||
    headers.has("content-range") ||
    headers.has("content-encoding") ||
    hasNoTransform(headers) ||
    hasNoTransform(request.headers) ||
    !(isSse(headers) || isJsonResponseContentType(headers.get("content-type")))
  )
    return null;

  const vary = headers
    .get("vary")
    ?.toLowerCase()
    .split(/\s*,\s*/);
  if (!vary?.includes("*") && !vary?.includes("accept-encoding")) {
    headers.append("vary", "Accept-Encoding");
  }
  const coding = negotiateEncoding(request.headers.get("accept-encoding"));
  if (coding) {
    headers.delete("content-length");
    headers.delete("content-md5");
    headers.delete("content-digest");
    headers.delete("etag");
  }
  return coding;
}

export function withResponseCompression(handle: (req: Request) => Response | Promise<Response>) {
  return async (request: Request): Promise<Response> => {
    const response = await handle(request);
    const headers = new Headers(response.headers);
    // 响应中的 Accept-Encoding 声明本资源可接受的后续请求体编码。
    headers.delete("accept-encoding");
    if (
      request.method === "POST" &&
      response.ok &&
      isJsonResponseContentType(request.headers.get("content-type"))
    ) {
      headers.set("accept-encoding", ACCEPT_ENCODINGS);
    }
    // 直接运行 next dev 时没有自定义 HTTP 服务器，应由 Next 自己负责压缩。
    const target: import("node:http").ServerResponse | undefined = encodingTarget();
    const coding = target && prepareClientEncoding(request, response, headers);
    if (target) {
      // Next 在写响应头时才协商内置 gzip，不能对已协商的数据再次编码。
      target.req.headers["accept-encoding"] = "identity";
    }
    if (!coding || !response.body) {
      if (
        headers.get("vary") === response.headers.get("vary") &&
        headers.get("accept-encoding") === response.headers.get("accept-encoding")
      )
        return response;
      return new Response(response.body, {
        status: response.status,
        statusText: response.statusText,
        headers,
      });
    }

    // SSE 每次写入立即刷新，同一响应共用一个连续的压缩流。
    const encoder = createEncoder(coding, isSse(headers));
    const input = Readable.fromWeb(response.body as import("node:stream/web").ReadableStream);
    // pipeline 双向传播失败和取消，保留下游背压。流错误由 Web reader 接收。
    const output = Readable.toWeb(encoder, {
      strategy: { highWaterMark: 32768, size: (chunk: Uint8Array) => chunk.byteLength },
    });
    pipeline(input, encoder, () => {});
    headers.set("content-encoding", coding);
    const encoded = new Response(output as ReadableStream<Uint8Array>, {
      status: response.status,
      statusText: response.statusText,
      headers,
    });
    target.setHeader("Content-Encoding", coding);
    return encoded;
  };
}
