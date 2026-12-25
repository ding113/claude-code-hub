import { describe, expect, it } from "vitest";
import {
  detectDeepSeekResponsesReasoningRectifierTrigger,
  isDeepSeekResponsesThinkingEnabled,
  isOfficialDeepSeekResponsesBaseUrl,
  normalizeDeepSeekResponsesReasoningInput,
  rectifyDeepSeekResponsesReasoning,
  rectifyDeepSeekResponsesReasoningBody,
  shouldRectifyDeepSeekResponsesReasoning,
} from "@/app/v1/_lib/proxy/deepseek-responses-reasoning-rectifier";

const PLACEHOLDER = {
  type: "reasoning",
  summary: [],
  content: [{ type: "reasoning_text", text: " " }],
};

const user = (text = "hi") => ({ type: "message", role: "user", content: text });
const assistant = (text = "done") => ({ type: "message", role: "assistant", content: text });
const reasoning = (text = "real reasoning") => ({
  type: "reasoning",
  summary: [],
  content: [{ type: "reasoning_text", text }],
});
const call = (id = "call_1", name = "probe") => ({
  type: "function_call",
  call_id: id,
  name,
  arguments: "{}",
});
const output = (id = "call_1", value = "7") => ({
  type: "function_call_output",
  call_id: id,
  output: value,
});
const customCall = (id = "custom_1") => ({
  type: "custom_tool_call",
  call_id: id,
  name: "apply_patch",
  input: "*** Begin Patch",
});
const customOutput = (id = "custom_1") => ({
  type: "custom_tool_call_output",
  call_id: id,
  output: "ok",
});

function normalize(input: unknown[]) {
  return normalizeDeepSeekResponsesReasoningInput(input);
}

describe("normalizeDeepSeekResponsesReasoningInput", () => {
  it("leaves tool-free conversations and references untouched", () => {
    const input = [user(), assistant()];
    const result = normalize(input);

    expect(result.applied).toBe(false);
    expect(result.input).toBe(input);
    expect(result).toMatchObject({
      insertedReasoningItems: 0,
      movedReasoningItems: 0,
      paddedReasoningItems: 0,
    });
  });

  it("inserts one placeholder before a tool-call step with no reasoning", () => {
    const input = [user("check"), call(), output(), assistant("7")];
    const result = normalize(input);

    expect(result.applied).toBe(true);
    expect(result.insertedReasoningItems).toBe(1);
    expect(result.movedReasoningItems).toBe(0);
    expect(result.paddedReasoningItems).toBe(0);
    expect(result.input).toEqual([user("check"), PLACEHOLDER, call(), output(), assistant("7")]);
  });

  it("inserts the placeholder at the start of a run that begins with assistant text", () => {
    const input = [user("check"), assistant("working"), call(), output()];
    const result = normalize(input);

    expect(result.input).toEqual([
      user("check"),
      PLACEHOLDER,
      assistant("working"),
      call(),
      output(),
    ]);
    expect(result.insertedReasoningItems).toBe(1);
  });

  it("pads summary-only reasoning with plaintext reasoning_text instead of inserting another item", () => {
    const compressed = {
      type: "reasoning",
      summary: [{ type: "summary_text", text: "compressed thought" }],
      encrypted_content: "opaque",
    };
    const input = [user(), compressed, call(), output()];
    const result = normalize(input);

    expect(result.applied).toBe(true);
    expect(result.paddedReasoningItems).toBe(1);
    expect(result.insertedReasoningItems).toBe(0);
    expect(result.input[1]).toEqual({
      ...compressed,
      content: [{ type: "reasoning_text", text: " " }],
    });
    expect(input[1]).toBe(compressed);
    expect("content" in compressed).toBe(false);
  });

  it.each([
    ["empty string", ""],
    ["null", null],
    ["missing", undefined],
  ])("replaces a %s reasoning_text text with a protocol placeholder", (_label, text) => {
    const part: Record<string, unknown> = { type: "reasoning_text" };
    if (text !== undefined) part.text = text;

    const input = [user(), { type: "reasoning", summary: [], content: [part] }, call(), output()];
    const result = normalize(input);

    expect(result.applied).toBe(true);
    expect(result.paddedReasoningItems).toBe(1);
    expect((result.input[1] as any).content).toEqual([{ type: "reasoning_text", text: " " }]);
  });

  it("keeps real reasoning_text byte-for-byte and returns the same input array", () => {
    const input = [user(), reasoning(), call(), output()];
    const result = normalize(input);

    expect(result.applied).toBe(false);
    expect(result.input).toBe(input);
    expect(result.paddedReasoningItems).toBe(0);
  });

  it("does not treat non-empty whitespace as empty", () => {
    const input = [user(), reasoning("  "), call(), output()];
    const result = normalize(input);

    expect(result.applied).toBe(false);
    expect(result.input).toBe(input);
  });

  it("moves an existing reasoning item ahead of assistant text and tool calls", () => {
    const realReasoning = reasoning("check first");
    const input = [user(), assistant("working"), realReasoning, call(), output(), assistant()];
    const result = normalize(input);

    expect(result.applied).toBe(true);
    expect(result.movedReasoningItems).toBe(1);
    expect(result.insertedReasoningItems).toBe(0);
    expect(result.input).toEqual([
      user(),
      realReasoning,
      assistant("working"),
      call(),
      output(),
      assistant(),
    ]);
  });

  it("repairs every tool step after a tool output", () => {
    const firstReasoning = reasoning();
    const input = [user(), firstReasoning, call("c1"), output("c1"), call("c2"), output("c2")];
    const result = normalize(input);

    expect(result.applied).toBe(true);
    expect(result.insertedReasoningItems).toBe(1);
    expect(result.input).toEqual([
      user(),
      firstReasoning,
      call("c1"),
      output("c1"),
      PLACEHOLDER,
      call("c2"),
      output("c2"),
    ]);
  });

  it("does not add reasoning before a plain final message after a tool output", () => {
    const firstReasoning = reasoning();
    const input = [user(), firstReasoning, call(), output(), assistant("final")];
    const result = normalize(input);

    expect(result.applied).toBe(false);
    expect(result.input).toBe(input);
    expect(result.insertedReasoningItems).toBe(0);
  });

  it("uses one placeholder for parallel tool calls in the same step", () => {
    const input = [user(), call("c1"), call("c2"), output("c1"), output("c2")];
    const result = normalize(input);

    expect(result.insertedReasoningItems).toBe(1);
    expect(result.input).toEqual([
      user(),
      PLACEHOLDER,
      call("c1"),
      call("c2"),
      output("c1"),
      output("c2"),
    ]);
  });

  it("handles custom_tool_call and custom_tool_call_output", () => {
    const input = [user(), customCall(), customOutput(), assistant()];
    const result = normalize(input);

    expect(result.insertedReasoningItems).toBe(1);
    expect(result.input).toEqual([user(), PLACEHOLDER, customCall(), customOutput(), assistant()]);
  });

  it("repairs a missing step in a new user turn without changing earlier turns", () => {
    const firstReasoning = reasoning();
    const input = [
      user("first"),
      firstReasoning,
      call("c1"),
      output("c1"),
      assistant("done"),
      user("second"),
      call("c2"),
      output("c2"),
    ];
    const result = normalize(input);

    expect(result.input).toEqual([
      user("first"),
      firstReasoning,
      call("c1"),
      output("c1"),
      assistant("done"),
      user("second"),
      PLACEHOLDER,
      call("c2"),
      output("c2"),
    ]);
    expect(result.insertedReasoningItems).toBe(1);
  });

  it("resets the post-tool state at unknown or non-assistant items", () => {
    const input = [
      user("first"),
      reasoning(),
      call("c1"),
      output("c1"),
      { type: "web_search_call" },
      assistant("plain message after foreign item"),
      user("next"),
      call("c2"),
      output("c2"),
    ];
    const result = normalize(input);

    expect(result.insertedReasoningItems).toBe(1);
    expect(result.input).toEqual([
      user("first"),
      reasoning(),
      call("c1"),
      output("c1"),
      { type: "web_search_call" },
      assistant("plain message after foreign item"),
      user("next"),
      PLACEHOLDER,
      call("c2"),
      output("c2"),
    ]);
  });

  it("is idempotent on an already normalized input", () => {
    const first = normalize([user(), call(), output()]);
    expect(first.applied).toBe(true);

    const second = normalize(first.input);
    expect(second.applied).toBe(false);
    expect(second.input).toBe(first.input);
    expect(second.insertedReasoningItems).toBe(0);
  });

  it("leaves malformed non-array reasoning content to upstream validation", () => {
    const input = [
      user(),
      { type: "reasoning", summary: [], content: "not-an-array" },
      call(),
      output(),
    ];
    const result = normalize(input);

    expect(result.applied).toBe(false);
    expect(result.input).toBe(input);
  });
});

describe("rectifyDeepSeekResponsesReasoning", () => {
  it("mutates message.input only when thinking is enabled", () => {
    const message: Record<string, unknown> = {
      model: "deepseek-flash",
      reasoning: { effort: "high" },
      input: [user(), call(), output()],
    };
    const result = rectifyDeepSeekResponsesReasoning(message);

    expect(result.applied).toBe(true);
    expect(result.insertedReasoningItems).toBe(1);
    expect(message.input).toEqual([user(), PLACEHOLDER, call(), output()]);
  });

  it("skips requests with thinking explicitly disabled", () => {
    const original = [user(), call(), output()];
    const message: Record<string, unknown> = {
      reasoning: { effort: "none" },
      input: original,
    };
    const result = rectifyDeepSeekResponsesReasoning(message);

    expect(result.applied).toBe(false);
    expect(message.input).toBe(original);
  });

  it("honors a provider reasoning effort override", () => {
    const high = { reasoning: { effort: "none" }, input: [user(), call(), output()] };
    expect(rectifyDeepSeekResponsesReasoning(high, "high").applied).toBe(true);

    const none = { reasoning: { effort: "high" }, input: [user(), call(), output()] };
    expect(rectifyDeepSeekResponsesReasoning(none, "none").applied).toBe(false);

    const inherited = { reasoning: { effort: "none" }, input: [user(), call(), output()] };
    expect(rectifyDeepSeekResponsesReasoning(inherited, "inherit").applied).toBe(false);
  });

  it("ignores non-array input", () => {
    const message: Record<string, unknown> = { reasoning: { effort: "high" }, input: "hello" };
    expect(rectifyDeepSeekResponsesReasoning(message).applied).toBe(false);
    expect(message.input).toBe("hello");
  });
});

describe("DeepSeek Responses eligibility", () => {
  it.each([
    "https://api.deepseek.com",
    "https://api.deepseek.com/",
    "https://api.deepseek.com/v1",
    "https://API.DEEPSEEK.COM:443/v1",
  ])("accepts the official endpoint %s", (baseUrl) => {
    expect(isOfficialDeepSeekResponsesBaseUrl(baseUrl)).toBe(true);
  });

  it.each([
    "http://api.deepseek.com",
    "https://api.deepseek.com.example",
    "https://other.example",
    "https://api.deepseek.com:8443",
    "not a url",
    "",
    null,
    undefined,
  ])("rejects non-official endpoint %s", (baseUrl) => {
    expect(isOfficialDeepSeekResponsesBaseUrl(baseUrl)).toBe(false);
  });

  it("requires thinking to be enabled unless the provider explicitly disables it", () => {
    expect(isDeepSeekResponsesThinkingEnabled({})).toBe(true);
    expect(isDeepSeekResponsesThinkingEnabled({ reasoning: { effort: "high" } })).toBe(true);
    expect(isDeepSeekResponsesThinkingEnabled({ reasoning: { effort: "none" } })).toBe(false);
    expect(isDeepSeekResponsesThinkingEnabled({ reasoning: { effort: "none" } }, "high")).toBe(
      true
    );
    expect(isDeepSeekResponsesThinkingEnabled({ reasoning: { effort: "high" } }, "none")).toBe(
      false
    );
    expect(isDeepSeekResponsesThinkingEnabled({ reasoning: { effort: "none" } }, "inherit")).toBe(
      false
    );
  });

  it("is limited to codex providers on the Responses endpoint with an array input", () => {
    const base = {
      providerType: "codex" as const,
      pathname: "/v1/responses",
      baseUrl: "https://api.deepseek.com",
      message: { reasoning: { effort: "high" }, input: [user()] } as Record<string, unknown>,
    };

    expect(shouldRectifyDeepSeekResponsesReasoning(base)).toBe(true);
    expect(shouldRectifyDeepSeekResponsesReasoning({ ...base, pathname: "/v1/responses/" })).toBe(
      true
    );
    expect(
      shouldRectifyDeepSeekResponsesReasoning({ ...base, providerType: "openai-compatible" })
    ).toBe(false);
    expect(
      shouldRectifyDeepSeekResponsesReasoning({ ...base, pathname: "/v1/chat/completions" })
    ).toBe(false);
    expect(
      shouldRectifyDeepSeekResponsesReasoning({ ...base, baseUrl: "https://other.example" })
    ).toBe(false);
    expect(
      shouldRectifyDeepSeekResponsesReasoning({
        ...base,
        message: { reasoning: { effort: "none" }, input: [user()] },
      })
    ).toBe(false);
    expect(
      shouldRectifyDeepSeekResponsesReasoning({
        ...base,
        message: { reasoning: { effort: "none" }, input: [user()] },
        reasoningEffortPreference: "high",
      })
    ).toBe(true);
    expect(
      shouldRectifyDeepSeekResponsesReasoning({
        ...base,
        message: { reasoning: { effort: "high" }, input: "hello" },
      })
    ).toBe(false);
  });
});

describe("DeepSeek Responses reactive trigger detection", () => {
  it("detects the official reasoning_text replay validation error", () => {
    expect(
      detectDeepSeekResponsesReasoningRectifierTrigger(
        "The reasoning_text in the thinking mode must be passed back to the API."
      )
    ).toBe("reasoning_text_required");
    expect(
      detectDeepSeekResponsesReasoningRectifierTrigger(
        'Upstream: {"error":{"message":"reasoning_text is required in thinking mode"}}'
      )
    ).toBe("reasoning_text_required");
  });

  it("ignores unrelated errors and rectifier messages", () => {
    expect(detectDeepSeekResponsesReasoningRectifierTrigger("context length exceeded")).toBeNull();
    expect(
      detectDeepSeekResponsesReasoningRectifierTrigger("reasoning_text received but invalid JSON")
    ).toBeNull();
    expect(
      detectDeepSeekResponsesReasoningRectifierTrigger("Invalid API key in thinking mode")
    ).toBeNull();
  });

  it("honors the provider reasoning effort override during rectification", () => {
    const input = [
      user(),
      call("c1"),
      { type: "function_call_output", call_id: "c1", output: "7" },
    ];
    expect(rectifyDeepSeekResponsesReasoning({ input }, "none").applied).toBe(false);
    expect(
      rectifyDeepSeekResponsesReasoning({ reasoning: { effort: "none" }, input }, "high").applied
    ).toBe(true);
    expect(
      rectifyDeepSeekResponsesReasoningBody({ reasoning: { effort: "none" }, input }).applied
    ).toBe(true);
  });
});
