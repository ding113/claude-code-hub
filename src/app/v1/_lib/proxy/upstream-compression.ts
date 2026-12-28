import { pipeline, type Readable } from "node:stream";
import { constants, createGunzip, createZstdDecompress } from "node:zlib";
import { logger } from "@/lib/logger";
import { nodeStreamToWebStreamSafe } from "./node-stream-to-web";
import { type ContentCoding, createEncoder, negotiateEncoding } from "./response-compression";

export interface UploadPlan {
  key: string;
  coding: ContentCoding | null;
}

// RFC 9110 §12.5.3：响应中的 Accept-Encoding 只适用于该资源的后续请求。
// 进程内短期记忆，重启或过期后再次从明文开始协商。
const uploadSupport = new Map<string, { coding: ContentCoding | null; until: number }>();
const MAX_RESOURCES = 1024;

export function planUpload(
  providerId: number,
  url: string,
  customHeaders?: Record<string, string> | null
): UploadPlan {
  // 只有管理员静态配置才能预先声明上传能力，绝不信任客户端传入或模板复制的编码头。
  const value = Object.entries(customHeaders ?? {}).find(
    ([name]) => name.toLowerCase() === "content-encoding"
  )?.[1];
  const configured = typeof value === "string" ? value.trim().toLowerCase() : "";
  const initial = configured === "zstd" || configured === "gzip" ? configured : null;
  const key = `${providerId}:${configured}:${url}`;
  const cached = uploadSupport.get(key);
  return { key, coding: cached && cached.until > Date.now() ? cached.coding : initial };
}

export function observeUploadSupport(
  plan: UploadPlan,
  status: number,
  acceptEncoding: string | null
): ContentCoding | null {
  if (status !== 415 && (status < 200 || status >= 300 || acceptEncoding === null)) {
    return plan.coding;
  }
  const coding = negotiateEncoding(acceptEncoding);
  // 原编码仍被明确列为可接受时，415 可能来自媒体类型，不能擅自重放。
  if (status === 415 && coding === plan.coding) return plan.coding;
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
  providerName: string
): ReadableStream<Uint8Array> {
  const coding = headers.get("content-encoding")?.trim().toLowerCase();
  if (coding !== "gzip" && coding !== "x-gzip" && coding !== "zstd") {
    return nodeStreamToWebStreamSafe(source, providerId, providerName);
  }
  const decoder =
    coding === "zstd"
      ? createZstdDecompress({ params: { [constants.ZSTD_d_windowLogMax]: 23 } })
      : createGunzip({
          flush: constants.Z_SYNC_FLUSH,
          finishFlush: constants.Z_SYNC_FLUSH,
        });

  // 双向销毁并向 Web reader 传递错误，不能在 cancel 竞争时调用 end()（#1147）。
  pipeline(source, decoder, (err) => {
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
  for (const name of [
    "content-encoding",
    "content-length",
    "content-md5",
    "content-digest",
    "etag",
  ]) {
    headers.delete(name);
  }
  return nodeStreamToWebStreamSafe(decoder, providerId, providerName);
}
