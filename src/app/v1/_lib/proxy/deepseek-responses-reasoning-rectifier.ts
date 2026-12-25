/**
 * DeepSeek Responses Reasoning Rectifier
 *
 * DeepSeek's official /responses endpoint validates thinking-mode history strictly:
 * each assistant step with a tool call (function_call / custom_tool_call) must carry
 * a non-empty plaintext reasoning_text item. summary-only and encrypted_content-only
 * reasoning items are ignored by DeepSeek, and an empty reasoning_text is rejected.
 *
 * Context compression and cross-provider fallback frequently leave a request with:
 * - no reasoning item before a tool-call step;
 * - a reasoning item carrying only summary/encrypted_content or an empty text part;
 * - the reasoning item placed after assistant text in the same step.
 *
 * This rectifier repairs only those contracts on the wire for the official DeepSeek
 * endpoint. The single-space reasoning_text is a protocol placeholder, not fabricated
 * model reasoning. Unrelated providers keep their original payload byte-for-byte.
 */

import { normalizeEndpointPath, V1_ENDPOINT_PATHS } from "./endpoint-paths";

type JsonRecord = Record<string, unknown>;

export type DeepSeekResponsesReasoningRectifierResult = {
  applied: boolean;
  insertedReasoningItems: number;
  movedReasoningItems: number;
  paddedReasoningItems: number;
};

export type DeepSeekResponsesReasoningRectifierContext = {
  providerType: string | null | undefined;
  pathname: string;
  baseUrl: string | null | undefined;
  message: Record<string, unknown>;
  reasoningEffortPreference?: string | null;
};

const REASONING_PLACEHOLDER_TEXT = " ";

function isRecord(value: unknown): value is JsonRecord {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function itemType(item: unknown): string | undefined {
  return isRecord(item) && typeof item.type === "string" ? item.type : undefined;
}

function isToolCall(item: unknown): boolean {
  const type = itemType(item);
  return type === "function_call" || type === "custom_tool_call";
}

function isAssistantMessage(item: unknown): boolean {
  if (!isRecord(item)) return false;
  const type = itemType(item);
  return (type === "message" || type === undefined) && item.role === "assistant";
}

function isAssistantStepItem(item: unknown): boolean {
  return itemType(item) === "reasoning" || isToolCall(item) || isAssistantMessage(item);
}

function createPlaceholderReasoningItem(): JsonRecord {
  return {
    type: "reasoning",
    summary: [],
    content: [{ type: "reasoning_text", text: REASONING_PLACEHOLDER_TEXT }],
  };
}

function normalizeReasoningContentParts(item: JsonRecord): unknown[] | null {
  const content = item.content;
  if (content !== undefined && content !== null && !Array.isArray(content)) {
    return null;
  }

  const parts = Array.isArray(content) ? content.slice() : [];
  let sawReasoningText = false;
  let changed = false;

  for (let index = 0; index < parts.length; index += 1) {
    const part = parts[index];
    if (!isRecord(part) || part.type !== "reasoning_text") continue;

    sawReasoningText = true;
    const text = part.text;
    if (text === undefined || text === null || text === "") {
      parts[index] = { ...part, text: REASONING_PLACEHOLDER_TEXT };
      changed = true;
    }
  }

  if (!sawReasoningText) {
    parts.push({ type: "reasoning_text", text: REASONING_PLACEHOLDER_TEXT });
    changed = true;
  }

  return changed ? parts : null;
}

function padReasoningItem(item: JsonRecord): { item: JsonRecord; changed: boolean } {
  const normalizedParts = normalizeReasoningContentParts(item);
  if (normalizedParts === null) {
    return { item, changed: false };
  }
  return { item: { ...item, content: normalizedParts }, changed: true };
}

/**
 * True only for the official DeepSeek HTTPS endpoint. Third-party gateways that
 * happen to serve DeepSeek models use different (or no) replay validation and must
 * not be rewritten.
 */
export function isOfficialDeepSeekResponsesBaseUrl(baseUrl: string | null | undefined): boolean {
  if (!baseUrl) return false;
  try {
    const url = new URL(baseUrl);
    if (url.protocol !== "https:") return false;
    if (url.hostname.toLowerCase() !== "api.deepseek.com") return false;
    return url.port === "" || url.port === "443";
  } catch {
    return false;
  }
}

/**
 * Whether the effective thinking mode is enabled. DeepSeek defaults to thinking
 * enabled when reasoning.effort is omitted; only an explicit "none" disables it.
 */
export function isDeepSeekResponsesThinkingEnabled(
  message: Record<string, unknown>,
  reasoningEffortPreference?: string | null
): boolean {
  if (reasoningEffortPreference && reasoningEffortPreference !== "inherit") {
    return reasoningEffortPreference.toLowerCase() !== "none";
  }

  const reasoning = message.reasoning;
  const effort = isRecord(reasoning) ? reasoning.effort : undefined;
  return !(typeof effort === "string" && effort.toLowerCase() === "none");
}

export type DeepSeekResponsesReasoningRectifierTrigger = "reasoning_text_required";

/**
 * Detect the official DeepSeek replay-validation error that can be repaired by
 * adding/moving the protocol-required plaintext reasoning_text placeholder.
 */
export function detectDeepSeekResponsesReasoningRectifierTrigger(
  errorMessage: string
): DeepSeekResponsesReasoningRectifierTrigger | null {
  if (!/reasoning_text/i.test(errorMessage)) return null;
  if (!/(thinking\s+mode|passed\s+back\s+to\s+the\s+api)/i.test(errorMessage)) return null;
  return "reasoning_text_required";
}

export function shouldRectifyDeepSeekResponsesReasoning(
  context: DeepSeekResponsesReasoningRectifierContext
): boolean {
  if (context.providerType !== "codex") return false;
  if (normalizeEndpointPath(context.pathname) !== V1_ENDPOINT_PATHS.RESPONSES) return false;
  if (!isOfficialDeepSeekResponsesBaseUrl(context.baseUrl)) return false;
  if (!isDeepSeekResponsesThinkingEnabled(context.message, context.reasoningEffortPreference)) {
    return false;
  }
  return Array.isArray(context.message.input);
}

type NormalizedInputResult = DeepSeekResponsesReasoningRectifierResult & {
  input: unknown[];
};

/**
 * Purely normalize a Responses API input array. Existing item objects are reused
 * unless a reasoning item needs padding; the returned array is new only when a
 * change is required.
 */
export function normalizeDeepSeekResponsesReasoningInput(
  input: readonly unknown[]
): NormalizedInputResult {
  const sanitized = new Array<unknown>(input.length);
  let paddedReasoningItems = 0;

  for (let index = 0; index < input.length; index += 1) {
    const item = input[index];
    if (itemType(item) === "reasoning" && isRecord(item)) {
      const padded = padReasoningItem(item);
      sanitized[index] = padded.item;
      if (padded.changed) paddedReasoningItems += 1;
    } else {
      sanitized[index] = item;
    }
  }

  const output: unknown[] = [];
  let insertedReasoningItems = 0;
  let movedReasoningItems = 0;
  let changed = paddedReasoningItems > 0;
  let index = 0;

  while (index < input.length) {
    let runEnd = index;
    let firstReasoningIndex = -1;
    let hasToolCall = false;

    while (runEnd < input.length && isAssistantStepItem(sanitized[runEnd])) {
      const item = sanitized[runEnd];
      const type = itemType(item);
      if (type === "reasoning") {
        if (firstReasoningIndex < 0) firstReasoningIndex = runEnd;
      } else if (type === "function_call" || type === "custom_tool_call") {
        hasToolCall = true;
      }
      runEnd += 1;
    }

    if (runEnd === index) {
      output.push(sanitized[index]);
      index += 1;
      continue;
    }

    const needsLeadingReasoning = hasToolCall;

    if (!needsLeadingReasoning) {
      for (let cursor = index; cursor < runEnd; cursor += 1) {
        output.push(sanitized[cursor]);
      }
    } else if (firstReasoningIndex < 0) {
      output.push(createPlaceholderReasoningItem());
      insertedReasoningItems += 1;
      changed = true;
      for (let cursor = index; cursor < runEnd; cursor += 1) {
        output.push(sanitized[cursor]);
      }
    } else if (firstReasoningIndex !== index) {
      output.push(sanitized[firstReasoningIndex]);
      movedReasoningItems += 1;
      changed = true;
      for (let cursor = index; cursor < runEnd; cursor += 1) {
        if (cursor !== firstReasoningIndex) output.push(sanitized[cursor]);
      }
    } else {
      for (let cursor = index; cursor < runEnd; cursor += 1) {
        output.push(sanitized[cursor]);
      }
    }

    index = runEnd;
  }

  return {
    applied: changed,
    input: changed ? output : (input as unknown[]),
    insertedReasoningItems,
    movedReasoningItems,
    paddedReasoningItems,
  };
}

/**
 * Rectify a Responses input array in place without re-checking thinking mode.
 * The reactive path uses this after the official endpoint itself confirmed the
 * request was in thinking mode with the reasoning_text replay error.
 */
export function rectifyDeepSeekResponsesReasoningBody(
  message: Record<string, unknown>
): DeepSeekResponsesReasoningRectifierResult {
  const result: DeepSeekResponsesReasoningRectifierResult = {
    applied: false,
    insertedReasoningItems: 0,
    movedReasoningItems: 0,
    paddedReasoningItems: 0,
  };

  if (!Array.isArray(message.input)) return result;

  const normalized = normalizeDeepSeekResponsesReasoningInput(message.input);
  if (!normalized.applied) return result;

  message.input = normalized.input;
  return {
    applied: true,
    insertedReasoningItems: normalized.insertedReasoningItems,
    movedReasoningItems: normalized.movedReasoningItems,
    paddedReasoningItems: normalized.paddedReasoningItems,
  };
}

/**
 * Rectify a Responses API request body in place when thinking mode is enabled.
 * Provider/endpoint eligibility must be checked by the caller before invoking.
 */
export function rectifyDeepSeekResponsesReasoning(
  message: Record<string, unknown>,
  reasoningEffortPreference?: string | null
): DeepSeekResponsesReasoningRectifierResult {
  if (!Array.isArray(message.input)) {
    return {
      applied: false,
      insertedReasoningItems: 0,
      movedReasoningItems: 0,
      paddedReasoningItems: 0,
    };
  }
  if (!isDeepSeekResponsesThinkingEnabled(message, reasoningEffortPreference)) {
    return {
      applied: false,
      insertedReasoningItems: 0,
      movedReasoningItems: 0,
      paddedReasoningItems: 0,
    };
  }

  return rectifyDeepSeekResponsesReasoningBody(message);
}
