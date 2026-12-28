import { pipeline, type Readable, type Transform } from "node:stream";
import { constants, createGunzip } from "node:zlib";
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
  isSse,
} from "./response-compression";
import { isJsonResponseContentType } from "./response-content-type";

export interface UploadPlan {
  key: string;
  coding: ContentCoding | null;
}

// RFC 9110 §12.5.3：响应中的 Accept-Encoding 只适用于该资源的后续请求。
// 进程内短期记忆，重启或过期后再次从明文开始协商。
const uploadSupport = new Map<string, { coding: ContentCoding | null; until: number }>();
const MAX_RESOURCES = 1024;

// 部分供应商忽略 q 值，只要看到 gzip 就会返回禁止转换的 gzip 流。
// 下一次正常请求只协商 zstd 和明文。不重发 POST，也不改变客户端的解码能力。
const streamOffers = new TTLMap<string, "try" | "zstd" | "both">({
  ttlMs: 300_000,
  maxSize: MAX_RESOURCES,
});

export function planStreamEncoding(providerId: number, url: string, headers: Headers) {
  const accept = headers.get("accept-encoding");
  if (!accept) return;
  const { coding, zstd, gzip, identity } = encodingPreferences(accept);
  if (coding !== "zstd" || !identity || !gzip || gzip >= zstd) return;

  const key = `${providerId}:${url}`;
  const offer = streamOffers.get(key);
  if (offer === "both") return;
  if (offer) {
    // 同一资源只让一个并发请求尝试，失败、取消或超时后保留双编码。
    if (offer === "try") streamOffers.set(key, "both");
    const preferred = accept.split(",").filter((item) => !/^\s*(?:x-)?gzip\s*(?:;|$)/i.test(item));
    headers.set("accept-encoding", preferred.join(","));
  }
  return { key, zstdOnly: !!offer };
}

export function observeStreamEncoding(
  plan: NonNullable<ReturnType<typeof planStreamEncoding>>,
  status: number,
  headers: Headers,
  original?: string
) {
  if (plan.zstdOnly && status === 406) streamOffers.set(plan.key, "both");
  if (status !== 200 || !isSse(headers)) return;
  const coding = original ?? headers.get("content-encoding")?.toLowerCase();
  if (plan.zstdOnly) {
    streamOffers.set(plan.key, coding === "zstd" ? "zstd" : "both");
  } else if ((coding === "gzip" || coding === "x-gzip") && hasNoTransform(headers)) {
    if (!streamOffers.has(plan.key)) streamOffers.set(plan.key, "try");
  }
}

export function configuredUpload(
  customHeaders?: Record<string, string> | null
): ContentCoding | null {
  // 只有管理员静态配置才能预先声明上传能力，绝不信任客户端传入或模板复制的编码头。
  const value = Object.entries(customHeaders ?? {}).find(
    ([name]) => name.toLowerCase() === "content-encoding"
  )?.[1];
  const configured = typeof value === "string" ? value.trim().toLowerCase() : "";
  return configured === "zstd" || configured === "gzip" ? configured : null;
}

export function planUpload(
  providerId: number,
  url: string,
  customHeaders?: Record<string, string> | null
): UploadPlan {
  const initial = configuredUpload(customHeaders);
  const key = `${providerId}:${initial ?? ""}:${url}`;
  const cached = uploadSupport.get(key);
  return { key, coding: cached && cached.until > Date.now() ? cached.coding : initial };
}

// undefined 表示没有可采纳的声明，null 表示改用明文。
export function negotiatedUploadCoding(
  current: ContentCoding | null,
  status: number,
  acceptEncoding: string | null
): ContentCoding | null | undefined {
  if (acceptEncoding === null || (status !== 415 && (status < 200 || status >= 300))) {
    return undefined;
  }
  const choices = encodingPreferences(acceptEncoding);
  const { coding } = choices;
  // 只在上游拒绝原编码且存在可接受的替代项时重试。不能把媒体类型错误当作编码错误。
  if (status === 415 && (choices[current ?? "identity"] > 0 || (!coding && !choices.identity))) {
    return undefined;
  }
  return coding;
}

export function observeUploadSupport(
  plan: UploadPlan,
  status: number,
  acceptEncoding: string | null
): ContentCoding | null {
  const coding = negotiatedUploadCoding(plan.coding, status, acceptEncoding);
  if (coding === undefined) return plan.coding;
  uploadSupport.delete(plan.key);
  if (uploadSupport.size >= MAX_RESOURCES) {
    const oldest = uploadSupport.keys().next().value;
    if (oldest !== undefined) uploadSupport.delete(oldest);
  }
  uploadSupport.set(plan.key, { coding, until: Date.now() + 300_000 });
  return coding;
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
  const coding = parseContentEncoding(headers.get("content-encoding")).join(",");
  if (coding !== "gzip" && coding !== "x-gzip" && coding !== "zstd") {
    return nodeStreamToWebStreamSafe(source, providerId, providerName);
  }
  const decoder =
    coding === "zstd"
      ? zstdDecoder({ params: { [constants.ZSTD_d_windowLogMax]: 23 } })
      : createGunzip(
          // Codex 供应商的 SSE 可能缺少类型或使用 application/octet-stream。
          isSse(headers) || (codexStream && !isJsonResponseContentType(headers.get("content-type")))
            ? { flush: constants.Z_SYNC_FLUSH, finishFlush: constants.Z_SYNC_FLUSH }
            : {}
        );

  // 双向销毁并向 Web reader 传递错误，不能在 cancel 竞争时调用 end()（#1147）。
  const tap = capture?.(coding === "x-gzip" ? "gzip" : coding);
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
