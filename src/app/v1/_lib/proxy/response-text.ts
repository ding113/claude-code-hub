import { logger } from "@/lib/logger";

/**
 * 读取响应体文本，但最多读取 `maxBytes` 字节。
 *
 * 注意：
 * - 该函数只用于启发式检测，不用于业务逻辑解析；
 * - 超过上限时会 fire-and-forget `cancel()` reader，避免继续占用资源；
 * - cancel() 不使用 await，因为对 tee 分支的 cancel 在推模式大流下可能长时间阻塞；
 * - 调用方应使用 `response.clone()`，避免消费掉原始响应体，影响后续透传/解析。
 */
export async function readResponseTextUpTo(
  response: Response,
  maxBytes: number,
  onChunk?: (value: Uint8Array) => void
): Promise<{ text: string; truncated: boolean }> {
  const reader = response.body?.getReader();
  if (!reader) {
    return { text: "", truncated: false };
  }

  const decoder = new TextDecoder();
  const chunks: string[] = [];
  let bytesRead = 0;
  let truncated = false;

  try {
    while (true) {
      const { done, value } = await reader.read();
      if (done) break;
      if (!value || value.byteLength === 0) continue;
      onChunk?.(value);

      const remaining = maxBytes - bytesRead;
      // 注意：remaining<=0 发生在“已经读到下一块 chunk”之后。
      // 对启发式嗅探而言，直接标记 truncated 并退出即可（等价于丢弃超出上限的后续字节），
      // 避免对超出部分做无谓的解码开销。
      if (remaining <= 0) {
        truncated = true;
        break;
      }

      if (value.byteLength > remaining) {
        chunks.push(decoder.decode(value.subarray(0, remaining), { stream: true }));
        bytesRead += remaining;
        truncated = true;
        break;
      }

      chunks.push(decoder.decode(value, { stream: true }));
      bytesRead += value.byteLength;
    }

    const flushed = decoder.decode();
    if (flushed) chunks.push(flushed);
  } finally {
    if (truncated) {
      // Fire-and-forget: do NOT await reader.cancel() here.
      // On tee'd ReadableStreams backed by push-mode Node streams (e.g. large chunked
      // responses via nodeStreamToWebStreamSafe), await cancel() can block indefinitely
      // because the tee controller waits for internal queue drainage while the other
      // branch has not started consuming yet. This deadlocks the main request path.
      reader.cancel().catch((cancelErr) => {
        logger.debug("readResponseTextUpTo: failed to cancel reader", {
          error: cancelErr,
        });
      });
    }

    try {
      reader.releaseLock();
    } catch (releaseErr) {
      logger.debug("readResponseTextUpTo: failed to release reader lock", {
        error: releaseErr,
      });
    }
  }

  return { text: chunks.join(""), truncated };
}
