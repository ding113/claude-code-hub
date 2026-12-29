import { pipeline, Readable } from "node:stream";
import { constants, createBrotliCompress, createGzip, createZstdCompress } from "node:zlib";
import { encodingTarget } from "../../../../../server-lib/response-encoding";
import { CORS_HEADERS } from "../cors";
import { isJsonResponseContentType } from "./response-content-type";
import { zstdLevel } from "./zstd-level";

const CONTENT_CODINGS = ["zstd", "br", "gzip"] as const;
export type ContentCoding = (typeof CONTENT_CODINGS)[number];
export const ACCEPT_ENCODINGS = CONTENT_CODINGS.join(", ");
export const STREAM_CODING_HEADER = "x-cch-routing-encoding";
export const UPSTREAM_CODING_HEADER = "x-cch-routing-upstream-encoding";
export const ENCODING_REJECTED = "NOT_ACCEPTABLE_ENCODING";
const DIGEST_HEADERS = ["content-md5", "content-digest", "repr-digest", "digest"];
export const REPRESENTATION_HEADERS = [...DIGEST_HEADERS, "etag"];

export function isContentCoding(value: unknown): value is ContentCoding {
  return CONTENT_CODINGS.some((coding) => coding === value);
}

// 仅在等权时拉开偏好，后备编码通常取原权重的 80%，三者等权时中间档取 90%。
// q 值精度为千分之一，下调后仍要高于客户端指定的所有较低权重。
function upstreamWeight(name: ContentCoding, prefs: ReturnType<typeof encodingPreferences>) {
  const weight = prefs[name];
  const tied = CONTENT_CODINGS.filter((other) => prefs[other] === weight);
  if (tied[0] === name) return weight;
  const hasFallback = tied.at(-1) !== name;
  let floor = 0;
  for (const q of [prefs.zstd, prefs.br, prefs.gzip, prefs.identity]) {
    if (q < weight) floor = Math.max(floor, q);
  }
  const min = Math.round(floor * 1000) + (hasFallback ? 2 : 1);
  const preferred = Math.floor((Math.round(weight * 1000) * (hasFallback ? 9 : 8)) / 10);
  return Math.min(weight, Math.max(min, preferred) / 1000);
}

export function upstreamAcceptEncoding(method: string, headers: Headers) {
  if (method === "HEAD" || headers.has("range") || hasNoTransform(headers)) return "identity";
  const accept = headers.get("accept-encoding") ?? ACCEPT_ENCODINGS;

  // 上游 SSE 可能禁止转换，不能代客户端接受其无法解码的原始帧。
  const preferences = encodingPreferences(accept);
  const explicitIdentity = /(?:^|,)\s*identity\s*(?:;|,|$)/i.test(accept);
  const codings: [string, number][] = [];
  for (const name of CONTENT_CODINGS) {
    if (preferences[name]) codings.push([name, upstreamWeight(name, preferences)]);
  }
  // 能在下行压缩时，明文只作上游最后的回退，避免供应商优先返回禁止转换的明文。
  // 直接运行 next dev 时只能委托 Next 压缩 gzip。
  if (!preferences.identity && preferences.coding && (preferences.gzip || encodingTarget())) {
    // q 最小步长为 0.001。仅在最低档已被占用时按原偏好留出一档。
    if (codings.some(([, q]) => q === 0.001)) {
      const ranked = [...codings].sort((a, b) => b[1] - a[1]);
      for (const [index, entry] of ranked.entries()) {
        entry[1] = Math.max(entry[1], (ranked.length + 1 - index) / 1000);
      }
    }
    codings.push(["identity", 0.001]);
  } else if (!preferences.coding || !preferences.identity || explicitIdentity) {
    codings.push(["identity", preferences.identity]);
  }
  return codings
    .map(([name, quality]) => (quality === 1 ? name : `${name};q=${quality}`))
    .join(", ");
}

// 只在内部控制通道携带等级，HTTP Content-Encoding 始终为标准编码名。
export function gatewayEncoding(coding: ContentCoding) {
  return coding === "zstd" ? `zstd;level=${zstdLevel()}` : coding;
}

export function createEncoder(coding: ContentCoding, sse = false) {
  if (coding === "br") {
    return createBrotliCompress({
      params: { [constants.BROTLI_PARAM_QUALITY]: 2, [constants.BROTLI_PARAM_LGWIN]: 17 },
      flush: sse ? constants.BROTLI_OPERATION_FLUSH : constants.BROTLI_OPERATION_PROCESS,
    });
  }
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

export function isSse(headers: Headers) {
  return /^text\/event-stream\s*(?:;|$)/i.test(headers.get("content-type") ?? "");
}

export function needsOriginalStream(headers: Headers) {
  return (
    headers.has("content-encoding") &&
    hasNoTransform(headers) &&
    (isSse(headers) || isJsonResponseContentType(headers.get("content-type"))) &&
    !!encodingTarget()
  );
}

// 不从 UA 推断能力。显式权重优先于通配符，等权时优先 zstd。
export function encodingPreferences(value: string | null, excluded?: ReadonlySet<ContentCoding>) {
  const weights = new Map<string, number>();
  for (const entry of value?.toLowerCase().split(",") ?? []) {
    const [name, ...params] = entry.trim().split(/\s*;\s*/);
    const quality = /^q\s*=\s*(0(?:\.\d{0,3})?|1(?:\.0{0,3})?)$/.exec(params.join(";"));
    weights.set(name, params.length ? Number(quality?.[1] ?? 0) : 1);
  }
  const wildcard = weights.get("*");
  const zstd = weights.get("zstd") ?? wildcard ?? 0;
  const br = weights.get("br") ?? wildcard ?? 0;
  const gzip = weights.get("gzip") ?? weights.get("x-gzip") ?? wildcard ?? 0;
  const identity = weights.get("identity") ?? (wildcard === 0 ? 0 : 1);
  const accepted = { zstd, br, gzip, identity };
  let coding: ContentCoding | null = null;
  for (const name of CONTENT_CODINGS) {
    if (!accepted[name] || excluded?.has(name)) continue;
    if (!coding || accepted[name] > accepted[coding]) coding = name;
  }
  if (coding && accepted[coding] < (weights.get("identity") ?? 0)) coding = null;
  return { coding, ...accepted };
}

export function clearRepresentationHeaders(headers: Headers) {
  headers.delete("content-length");
  for (const name of REPRESENTATION_HEADERS) headers.delete(name);
}

// 已绑定摘要的正文不能在最后一步改变字节，否则上游无法验证。
export function canEncodeUpload(headers: Headers) {
  return !hasNoTransform(headers) && !DIGEST_HEADERS.some((name) => headers.has(name));
}

export function notAcceptableEncoding() {
  return new Response(null, { status: 406, headers: { ...CORS_HEADERS, vary: "Accept-Encoding" } });
}

export function hasNoTransform(headers: Headers): boolean {
  return !!headers
    .get("cache-control")
    ?.split(",")
    .some((directive) => directive.trim().toLowerCase() === "no-transform");
}

export function varyOnAcceptEncoding(headers: Headers) {
  const vary = headers
    .get("vary")
    ?.toLowerCase()
    .split(/\s*,\s*/);
  if (!vary?.includes("*") && !vary?.includes("accept-encoding")) {
    headers.append("vary", "Accept-Encoding");
  }
}

function canEncodeResponse(request: Request, response: Response, headers: Headers) {
  return (
    !!response.body &&
    request.method !== "HEAD" &&
    !request.headers.has("range") &&
    response.status !== 206 &&
    !headers.has("content-range") &&
    (!headers.has("content-encoding") ||
      headers.get("content-encoding")?.toLowerCase() === "identity") &&
    !hasNoTransform(headers) &&
    !hasNoTransform(request.headers) &&
    (isSse(headers) || isJsonResponseContentType(headers.get("content-type")))
  );
}

// 非流式计量和实际交付共用同一判断。只有显式排除明文的请求才需要检查。
export function rejectsResponseEncoding(
  request: Request | undefined,
  response: Response,
  preferences?: ReturnType<typeof encodingPreferences>
) {
  if (!request || request.method === "HEAD" || request.method === "OPTIONS") return false;
  if (!preferences) {
    const accept = request.headers.get("accept-encoding");
    if (!accept || !/identity|\*/i.test(accept)) return false;
    preferences = encodingPreferences(accept);
  }
  if (preferences.identity) return false;
  const { headers } = response;
  if (
    !response.body ||
    headers.has(STREAM_CODING_HEADER) ||
    (headers.has("content-encoding") &&
      headers.get("content-encoding")?.toLowerCase() !== "identity")
  )
    return false;
  if (encodingTarget())
    return !preferences.coding || !canEncodeResponse(request, response, headers);
  // next dev 只能委托 Next 为可转换的文本和 JSON 压缩 gzip。
  const type = headers.get("content-type");
  return (
    !preferences.gzip ||
    hasNoTransform(headers) ||
    !(type?.toLowerCase().startsWith("text/") || isJsonResponseContentType(type))
  );
}

// 普通响应和 Go 直发的 SSE 必须使用同一协商结果。只改客户端副本的头。
export function prepareClientEncoding(
  request: Request,
  response: Response,
  headers: Headers,
  coding = encodingPreferences(request.headers.get("accept-encoding")).coding
): ContentCoding | null {
  if (!canEncodeResponse(request, response, headers)) return null;

  varyOnAcceptEncoding(headers);
  if (coding) clearRepresentationHeaders(headers);
  return coding;
}

export function withResponseCompression(handle: (req: Request) => Response | Promise<Response>) {
  return async (request: Request): Promise<Response> => {
    // 在创建上游请求和认领 Go 直发流之前拒绝不可满足的协商。
    const preferences = encodingPreferences(request.headers.get("accept-encoding"));
    const requiresCoding =
      request.method !== "OPTIONS" && request.method !== "HEAD" && !preferences.identity;
    if (
      requiresCoding &&
      (!preferences.coding || request.headers.has("range") || hasNoTransform(request.headers))
    ) {
      return notAcceptableEncoding();
    }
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
    const coding = target && prepareClientEncoding(request, response, headers, preferences.coding);
    if (target) {
      // Next 在写响应头时才协商内置 gzip，不能对已协商的数据再次编码。
      target.req.headers["accept-encoding"] = "identity";
      const original = headers.get("content-encoding");
      if (isContentCoding(original)) target.setHeader("Content-Encoding", original);
    }
    if (!coding || !response.body) {
      // 直到收到响应才知道媒体类型与 no-transform。Go 直发的编码已在交接时确定。
      if (requiresCoding && rejectsResponseEncoding(request, response, preferences)) {
        void response.body?.cancel(ENCODING_REJECTED).catch(() => {});
        return notAcceptableEncoding();
      }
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
