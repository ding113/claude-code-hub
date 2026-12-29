import type { ParsedSSEEvent } from "@/types/message";

// 仅对开启 SSE 格式修复的计量副本识别非标准 data 字段，保留原始传输和回放字节。
export function readSSEDataField(line: string, repair = false): string | null {
  if (line.startsWith("data:")) return line.slice(5);
  if (!repair) return null;
  // 对齐 SseFixer 的两类修复：大小写变体，或小写 data 后多出空白。
  if (/^data:/i.test(line)) return line.slice(5);
  const field = /^data[ \t]+:/.exec(line);
  return field ? line.slice(field[0].length) : null;
}

/**
 * 解析 SSE 流数据为结构化事件数组
 */
export function parseSSEData(sseText: string, repairDataFields = false): ParsedSSEEvent[] {
  const events: ParsedSSEEvent[] = [];

  let eventName = "";
  let dataLines: string[] = [];

  const flushEvent = () => {
    // 修改：支持没有 event: 前缀的纯 data: 格式（Gemini 流式响应）
    // 如果没有 eventName，使用默认值 "message"
    if (dataLines.length === 0) {
      eventName = "";
      dataLines = [];
      return;
    }

    const dataStr = dataLines.join("\n");

    try {
      const data = JSON.parse(dataStr);
      events.push({ event: eventName || "message", data });
    } catch {
      events.push({ event: eventName || "message", data: dataStr });
    }

    eventName = "";
    dataLines = [];
  };

  // 禁止转换的压缩流未经修复器，SSE 本身允许 CR、LF、CRLF 和开头的 BOM。
  const text = sseText.charCodeAt(0) === 0xfeff ? sseText.slice(1) : sseText;
  const lines = text.includes("\r") ? text.split(/\r\n?|\n/) : text.split("\n");

  for (const rawLine of lines) {
    const line = rawLine.trimEnd();

    if (!line) {
      flushEvent();
      continue;
    }

    if (line.startsWith(":")) {
      continue;
    }

    if (line.startsWith("event:")) {
      eventName = line.substring(6).trim();
      continue;
    }

    let value = readSSEDataField(line, repairDataFields);
    if (value !== null) {
      if (value.startsWith(" ")) {
        value = value.slice(1);
      }
      dataLines.push(value);
    }
  }

  flushEvent();

  return events;
}

/**
 * 严格检测文本是否“看起来像” SSE。
 *
 * 只认行首的 `event:` / `data:`（或前置注释行 `:`），避免 JSON 里包含 "data:" 误判。
 */
export function isSSEText(text: string, repairDataFields = false): boolean {
  let start = 0;

  for (let i = 0; i <= text.length; i += 1) {
    if (i !== text.length && text.charCodeAt(i) !== 10 && text.charCodeAt(i) !== 13) continue;

    const line = text.slice(start, i).trim();
    start = i + 1;

    if (!line) continue;
    if (line.startsWith(":")) continue;

    return line.startsWith("event:") || readSSEDataField(line, repairDataFields) !== null;
  }

  return false;
}

/**
 * 用于 UI 展示的 SSE 解析（在 parseSSEData 基础上做轻量清洗）。
 */
export function parseSSEDataForDisplay(sseText: string): ParsedSSEEvent[] {
  return parseSSEData(sseText).filter((evt) => {
    if (typeof evt.data !== "string") return true;
    return evt.data.trim() !== "[DONE]";
  });
}
