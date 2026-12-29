import { pipeline, type Readable, type Transform } from "node:stream";
import { constants, createBrotliDecompress, createGunzip } from "node:zlib";
import { TTLMap } from "@/lib/cache/ttl-map";
import { logger } from "@/lib/logger";
import { zstdDecoder } from "@/lib/zstd-stream";
import { nodeStreamToWebStreamSafe } from "./node-stream-to-web";
import { parseContentEncoding } from "./request-body-codec";
import {
  type ContentCoding,
  clearRepresentationHeaders,
  createEncoder,
  encodingPreferences,
  hasNoTransform,
  isContentCoding,
  isSse,
} from "./response-compression";
import { isJsonResponseContentType } from "./response-content-type";
import { readResponseTextUpTo } from "./response-text";

export interface UploadPlan {
  key?: string;
  providerId?: number;
  mode: "probe" | "negotiate" | "identity";
  coding: ContentCoding | null;
  preferred?: ContentCoding;
  confirmEncoding?: () => void;
}

// 按资源记忆上游声明或成功回退的格式。进程内按访问过期，不定时扫描或续期。
const MAX_RESOURCES = 1024;
const ENCODING_TTL_MS = 12 * 60 * 60 * 1000;
const uploadSupport = new TTLMap<string, ContentCoding | null>({
  ttlMs: ENCODING_TTL_MS,
  maxSize: MAX_RESOURCES,
});

// 部分供应商忽略 q 值，优先返回禁止转换的 gzip 或 br 流。
// 下一次正常请求只协商 zstd 和明文。不重发 POST，也不改变客户端的解码能力。
const streamOffers = new TTLMap<string, "try" | "zstd" | "normal">({
  ttlMs: ENCODING_TTL_MS,
  maxSize: MAX_RESOURCES,
});

interface StreamEncodingPlan {
  key: string;
  zstdOnly: boolean;
  probing: boolean;
  br: number;
  gzip: number;
  confirmEncoding?: () => void;
}

export function planStreamEncoding(
  providerId: number,
  url: string,
  headers: Headers,
  clientAccept = headers.get("accept-encoding")
): StreamEncodingPlan | undefined {
  const accept = headers.get("accept-encoding");
  if (!accept || !clientAccept) return;
  const { coding, zstd, br, gzip, identity } = encodingPreferences(accept);
  const fallback = Math.max(br, gzip);
  if (coding !== "zstd" || !identity || !fallback || fallback >= zstd) return;
  // 供应商自定义头或过滤器可能覆盖协商结果，不能据此去掉客户端必需的回退。
  if (clientAccept !== accept) {
    const client = encodingPreferences(clientAccept);
    if (client.coding !== "zstd" || !client.identity) return;
  }

  const key = `${providerId}:${url}`;
  const offer = streamOffers.get(key);
  if (offer === "normal") return;
  if (offer) {
    // 同一资源只让一个并发请求尝试，失败、取消或超时后保留常规协商。
    if (offer === "try") streamOffers.set(key, "normal");
    const preferred = zstd === 1 ? "zstd" : `zstd;q=${zstd}`;
    const plain = identity === 1 ? "" : `, identity;q=${identity}`;
    headers.set("accept-encoding", preferred + plain);
  }
  return { key, zstdOnly: !!offer, probing: offer === "try", br, gzip };
}

function responseCoding(value: string | null) {
  const coding = parseContentEncoding(value).join(",");
  return coding === "x-gzip" ? "gzip" : coding;
}

export function observeStreamEncoding(
  plan: StreamEncodingPlan,
  status: number,
  headers: Headers,
  original?: string
) {
  const { key } = plan;
  // 上传重试会复用本次协商。只有最终选中且通过校验的流才能确认编码。
  plan.confirmEncoding = undefined;
  if (plan.zstdOnly && status === 406) streamOffers.set(key, "normal");
  if (status !== 200 || !isSse(headers)) return;
  const coding = responseCoding(original ?? headers.get("content-encoding"));
  if (plan.zstdOnly) {
    if (coding !== "zstd") streamOffers.set(key, "normal");
    else if (plan.probing) plan.confirmEncoding = () => streamOffers.set(key, "zstd");
  } else if ((coding === "br" || coding === "gzip") && plan[coding] && hasNoTransform(headers)) {
    plan.confirmEncoding = () => {
      if (!streamOffers.has(key)) streamOffers.set(key, "try");
    };
  }
}

// 连接测试不传供应商 ID，不读写线上缓存。
export function planUpload(
  providerId: number | null,
  url: string,
  customHeaders?: Record<string, string> | null,
  probe = false
): UploadPlan {
  // 仅管理员的静态配置可覆盖首选编码，客户端请求头和模板不能指定上游编码。
  const value = Object.entries(customHeaders ?? {}).find(
    ([name]) => name.toLowerCase() === "content-encoding"
  )?.[1];
  const configured = typeof value === "string" ? value.trim().toLowerCase() : "";
  if (configured === "identity") return { mode: "identity", coding: null };
  const mode = probe ? "probe" : "negotiate";
  const preferred = isContentCoding(configured) ? configured : undefined;
  const initial = preferred ?? (probe ? "zstd" : null);
  if (providerId === null) return { mode, coding: initial };
  const key = `${providerId}:${mode}:${initial ?? ""}:${url}`;
  const cached = uploadSupport.get(key);
  return { key, providerId, mode, preferred, coding: cached === undefined ? initial : cached };
}

function isEncodingError(text: unknown) {
  if (typeof text !== "string") return false;
  return (
    /(?:unsupported|invalid|unknown|unrecognized)[ _-]+(?:request[ _-]+)?(?:content[ _-]?encoding|compression)|content[ _-]?encoding.{0,64}(?:unsupported|not supported|invalid)/i.test(
      text
    ) ||
    /failed to decompress|decompression failed|解压失败|不支持的压缩/i.test(text) ||
    // 不识别 Content-Encoding 的网关可能把压缩后的请求体当成 UTF-8 JSON。
    /(?:request body|payload).{0,24}(?:invalid json|not valid json|not valid utf-?8)|invalid character .{1,12} looking for beginning of value|^(?:invalid[_ ]json(?:[_ ](?:body|payload))?|json_invalid)(?:[.:]|$)|could not parse (?:the )?json body|error parsing the (?:request )?body/i.test(
      text
    )
  );
}

// 只检查诊断字段。错误响应可能原样包含模型名、用户输入或无关参数。
function hasEncodingError(error: unknown): boolean {
  if (!error || typeof error !== "object") return isEncodingError(error);
  const { message, type, code, detail, loc } = error as Record<string, unknown>;
  // FastAPI 的 json_invalid 也用于字段校验。只有整个请求体或解析偏移量能指向正文解码失败。
  if (
    loc !== undefined &&
    !(
      Array.isArray(loc) &&
      loc[0] === "body" &&
      (loc.length === 1 || (loc.length === 2 && Number.isSafeInteger(loc[1]) && loc[1] >= 0))
    )
  )
    return false;
  return [message, type, code, detail].some(isEncodingError);
}

async function rejectedUpload(response: Response) {
  if (response.status === 415 || response.status === 411) return true;
  if (response.status !== 400 && response.status !== 422) return false;
  try {
    const { text } = await readResponseTextUpTo(response.clone(), 4096);
    const body = text.trim();
    if (!body.startsWith("{") && !body.startsWith("[")) return isEncodingError(body);
    const error = JSON.parse(body);
    return (
      hasEncodingError(error) ||
      hasEncodingError(error.error) ||
      (Array.isArray(error.detail) && error.detail.some(hasEncodingError))
    );
  } catch {
    // 正文中断或不完整时保留原 HTTP 错误，不据此重放。
    return false;
  }
}

// 未声明能力时先尝试兼容面较广的 gzip。显式声明时只选对方接受的编码。
const UPLOAD_FALLBACKS = ["gzip", "br"] as const;

// 只保留缓存所需的小字段，不能让长流持有请求体或重试响应。
function encodingConfirmation(
  key: string,
  providerId: number | undefined,
  coding: ContentCoding | null
) {
  return () => {
    uploadSupport.set(key, coding);
    logger.info("ProxyForwarder: remembered upstream upload encoding", {
      providerId,
      coding: coding ?? "identity",
    });
  };
}

// 生产转发与连接测试共用此逻辑，测试不传 key，不会影响线上缓存。
export async function sendWithUploadFallback(
  plan: UploadPlan,
  send: (coding: ContentCoding | null) => Promise<Response>,
  signal?: AbortSignal | null
): Promise<Response> {
  let coding = plan.coding;
  let response = await send(coding);
  if (plan.mode === "identity") return response;
  const probe = plan.mode === "probe";
  if (response.ok) {
    // RFC 9110 §12.5.3：成功响应中的 Accept-Encoding 适用于该资源的后续请求。
    if (!probe && plan.key) {
      const hint = response.headers.get("accept-encoding");
      if (hint !== null) {
        const choices = encodingPreferences(hint);
        const next = plan.preferred && choices[plan.preferred] ? plan.preferred : choices.coding;
        if (next !== coding && (next || choices.identity)) {
          plan.confirmEncoding = encodingConfirmation(plan.key, plan.providerId, next);
        }
      }
    }
    return response;
  }
  // 标准协商只在 415 明确排除当前编码、同时给出替代选项时重试一次。
  if ((!probe || !coding) && response.status !== 415) return response;
  if (!probe && !response.headers.has("accept-encoding")) return response;
  const rejected = new Set<ContentCoding>();
  let accept: string | null = null;
  while (!signal?.aborted && (await rejectedUpload(response))) {
    if (coding) rejected.add(coding);
    const hint = response.headers.get("accept-encoding");
    accept = hint ?? accept;
    const choices = accept === null ? null : encodingPreferences(accept, rejected);
    // 415 仍声明支持本次编码，可能拒绝的是媒体类型。
    if (!coding && !choices) break;
    if (response.status === 415 && hint !== null && choices?.[coding ?? "identity"]) break;
    // 流式压缩没有固定长度。411 要求 Content-Length，直接改用原始 JSON。
    const next: ContentCoding | null =
      response.status === 411
        ? null
        : choices
          ? choices.coding
          : (UPLOAD_FALLBACKS.find((item) => !rejected.has(item)) ?? null);
    if ((!next && (!plan.coding || (choices && !choices.identity))) || signal?.aborted) break;
    logger.warn("ProxyForwarder: upstream rejected upload compression", {
      providerId: plan.providerId,
      status: response.status,
      rejected: coding ?? "identity",
      retry: next ?? "identity",
    });
    void response.body?.cancel().catch(() => {});
    coding = next;
    response = await send(coding);
    if (!probe || !coding) break;
  }
  if (response.ok && plan.key) {
    // HTTP 200 仍可能是错误 JSON、损坏的压缩帧或未完成的 SSE。
    plan.confirmEncoding = encodingConfirmation(plan.key, plan.providerId, coding);
  }
  return response;
}

export function encodedUpload(body: string | Uint8Array, coding: ContentCoding) {
  const encoder = createEncoder(coding);
  encoder.end(body);
  return encoder;
}

// 直发 SSE 已在 Go 解码。普通响应、代理连接及错误正文从这里进入解析和计费。
export function upstreamBody(
  source: Readable,
  headers: Headers,
  providerId: number,
  providerName: string,
  capture?: (coding: ContentCoding) => Transform,
  codexStream = false
): ReadableStream<Uint8Array> {
  const coding = responseCoding(headers.get("content-encoding"));
  if (!isContentCoding(coding)) {
    return nodeStreamToWebStreamSafe(source, providerId, providerName);
  }
  const decoder =
    coding === "zstd"
      ? zstdDecoder({ params: { [constants.ZSTD_d_windowLogMax]: 23 } })
      : coding === "br"
        ? createBrotliDecompress()
        : createGunzip(
            // Codex 供应商的 SSE 可能缺少类型或使用 application/octet-stream。
            isSse(headers) ||
              (codexStream && !isJsonResponseContentType(headers.get("content-type")))
              ? { flush: constants.Z_SYNC_FLUSH, finishFlush: constants.Z_SYNC_FLUSH }
              : {}
          );

  // 双向销毁并向 Web reader 传递错误，不能在 cancel 竞争时调用 end()（#1147）。
  const tap = capture?.(coding);
  pipeline(tap ? [source, tap, decoder] : [source, decoder], (err) => {
    if (!err) return;
    const expected = [
      "ECONNRESET",
      "UND_ERR_SOCKET",
      "UND_ERR_ABORTED",
      "ABORT_ERR",
      "ERR_STREAM_PREMATURE_CLOSE",
    ].includes((err as NodeJS.ErrnoException).code ?? "");
    const log = expected ? logger.debug : logger.warn;
    log("ProxyForwarder: response decompression failed", {
      providerId,
      providerName,
      coding,
      error: err.message,
    });
  });
  headers.delete("content-encoding");
  clearRepresentationHeaders(headers);
  return nodeStreamToWebStreamSafe(decoder, providerId, providerName);
}
