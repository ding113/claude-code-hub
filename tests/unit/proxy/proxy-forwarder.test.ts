import { describe, expect, it } from "vitest";
import type { Provider } from "@/types/provider";
import { DEFAULT_CODEX_USER_AGENT, ProxyForwarder } from "@/app/v1/_lib/proxy/forwarder";
import { ProxySession } from "@/app/v1/_lib/proxy/session";
import {
  INTERNAL_SECRET_HEADER,
  RESPONSES_WS_SESSION_HEADER,
  WS_FORWARD_FLAG_HEADER,
} from "@/app/v1/_lib/responses-ws/internal-secret";

function createSession({
  userAgent,
  headers,
}: {
  userAgent: string | null;
  headers: Headers;
}): ProxySession {
  const session = Object.create(ProxySession.prototype);

  Object.assign(session, {
    startTime: Date.now(),
    method: "POST",
    requestUrl: new URL("https://example.com/v1/messages"),
    headers,
    originalHeaders: new Headers(headers),
    headerLog: JSON.stringify(Object.fromEntries(headers.entries())),
    request: { message: {}, log: "" },
    userAgent,
    context: null,
    clientAbortSignal: null,
    userName: "test-user",
    authState: null,
    provider: null,
    messageContext: null,
    sessionId: null,
    requestSequence: 1,
    originalFormat: "claude",
    providerType: null,
    originalModelName: null,
    originalUrlPathname: null,
    providerChain: [],
    cacheTtlResolved: null,
    context1mApplied: false,
    cachedPriceData: undefined,
    cachedBillingModelSource: undefined,
    isHeaderModified: (key: string) => {
      const original = session.originalHeaders?.get(key);
      const current = session.headers.get(key);
      return original !== current;
    },
  });

  return session as any;
}

function createCodexProvider(): Provider {
  return {
    providerType: "codex",
    url: "https://example.com/v1/responses",
    key: "test-outbound-key",
    preserveClientIp: false,
  } as unknown as Provider;
}

function createOpenAIProvider(): Provider {
  return {
    providerType: "openai-compatible",
    url: "https://openai.example.com/v1/chat/completions",
    key: "test-outbound-key",
    preserveClientIp: false,
  } as unknown as Provider;
}

function createClaudeProvider(url = "https://api.anthropic.com/v1/messages"): Provider {
  return {
    providerType: "claude",
    url,
    key: "test-outbound-key",
    preserveClientIp: false,
  } as unknown as Provider;
}

function createClaudeAuthProvider(): Provider {
  return {
    providerType: "claude-auth",
    url: "https://relay.example.com/v1/messages",
    key: "test-outbound-key",
    preserveClientIp: false,
  } as unknown as Provider;
}

function createGeminiProvider(providerType: "gemini" | "gemini-cli"): Provider {
  return {
    providerType,
    url: "https://generativelanguage.googleapis.com/v1beta",
    key: "test-outbound-key",
    preserveClientIp: false,
  } as unknown as Provider;
}

function buildHeaders(session: ProxySession, provider: Provider): Headers {
  const forwarder = ProxyForwarder as unknown as {
    buildHeaders: (session: ProxySession, provider: Provider, upstreamBaseUrl: string) => Headers;
  };
  return forwarder.buildHeaders(
    session,
    provider,
    ((provider as { url?: string }).url ?? "https://example.com").toString()
  );
}

function createAuthLeakSession(): ProxySession {
  return createSession({
    userAgent: "Original-UA/1.0",
    headers: new Headers([
      ["authorization", "Bearer proxy-user-bearer-should-not-leak"],
      ["x-api-key", "proxy-user-key-should-not-leak"],
    ]),
  });
}

describe("ProxyForwarder - buildHeaders User-Agent resolution", () => {
  it("应该优先使用过滤器修改的 user-agent（Codex provider）", () => {
    const session = createSession({
      userAgent: "Original-UA/1.0",
      headers: new Headers([["user-agent", "Filtered-UA/2.0"]]),
    });
    // 设置 originalHeaders 为不同值以模拟过滤器修改
    (session as any).originalHeaders = new Headers([["user-agent", "Original-UA/1.0"]]);

    const provider = createCodexProvider();
    const resultHeaders = buildHeaders(session, provider);

    expect(resultHeaders.get("user-agent")).toBe("Filtered-UA/2.0");
  });

  it("应该使用原始 user-agent 当未被过滤器修改时", () => {
    const session = createSession({
      userAgent: "Original-UA/1.0",
      headers: new Headers([["user-agent", "Original-UA/1.0"]]),
    });
    // 原始和当前相同
    (session as any).originalHeaders = new Headers([["user-agent", "Original-UA/1.0"]]);

    const provider = createCodexProvider();
    const resultHeaders = buildHeaders(session, provider);

    expect(resultHeaders.get("user-agent")).toBe("Original-UA/1.0");
  });

  it("应该使用原始 user-agent 当过滤器删除 header 时", () => {
    const session = createSession({
      userAgent: "Original-UA/1.0",
      headers: new Headers(), // user-agent 被删除
    });
    // originalHeaders 包含 user-agent，但当前 headers 没有
    (session as any).originalHeaders = new Headers([["user-agent", "Original-UA/1.0"]]);

    const provider = createCodexProvider();
    const resultHeaders = buildHeaders(session, provider);

    expect(resultHeaders.get("user-agent")).toBe("Original-UA/1.0");
  });

  it("应该使用兜底 user-agent 当原始值为空且未修改时", () => {
    const session = createSession({
      userAgent: null,
      headers: new Headers(),
    });
    (session as any).originalHeaders = new Headers();

    const provider = createCodexProvider();
    const resultHeaders = buildHeaders(session, provider);

    expect(resultHeaders.get("user-agent")).toBe(DEFAULT_CODEX_USER_AGENT);
  });

  it("应该保留过滤器设置的空字符串 user-agent", () => {
    const session = createSession({
      userAgent: "Original-UA/1.0",
      headers: new Headers([["user-agent", ""]]), // 空字符串
    });
    // originalHeaders 包含原始 UA，但当前是空字符串
    (session as any).originalHeaders = new Headers([["user-agent", "Original-UA/1.0"]]);

    const provider = createCodexProvider();
    const resultHeaders = buildHeaders(session, provider);

    // 空字符串应该被保留（使用 ?? 而非 ||）
    expect(resultHeaders.get("user-agent")).toBe("");
  });

  it("应该剥离 transfer-encoding 这类传输层 header，避免向上游继续透传", () => {
    const session = createSession({
      userAgent: "Original-UA/1.0",
      headers: new Headers([
        ["user-agent", "Original-UA/1.0"],
        ["connection", "keep-alive"],
        ["transfer-encoding", "chunked"],
        ["content-length", "123"],
      ]),
    });

    const provider = createCodexProvider();
    const resultHeaders = buildHeaders(session, provider);

    expect(resultHeaders.get("connection")).toBeNull();
    expect(resultHeaders.get("transfer-encoding")).toBeNull();
    expect(resultHeaders.get("content-length")).toBeNull();
  });

  it("应该剥离 WS 内部隧道 header，避免把 loopback secret 透传给上游", () => {
    const session = createSession({
      userAgent: "Original-UA/1.0",
      headers: new Headers([
        ["user-agent", "Original-UA/1.0"],
        ["x-cch-client-transport", "websocket"],
        [WS_FORWARD_FLAG_HEADER, "1"],
        [RESPONSES_WS_SESSION_HEADER, "client-session-1"],
        [INTERNAL_SECRET_HEADER, "loopback-secret-should-stay-local"],
      ]),
    });

    const provider = createCodexProvider();
    const resultHeaders = buildHeaders(session, provider);

    expect(resultHeaders.get("x-cch-client-transport")).toBeNull();
    expect(resultHeaders.get(WS_FORWARD_FLAG_HEADER)).toBeNull();
    expect(resultHeaders.get(RESPONSES_WS_SESSION_HEADER)).toBeNull();
    expect(resultHeaders.get(INTERNAL_SECRET_HEADER)).toBeNull();
  });
});

describe("ProxyForwarder - buildHeaders auth minimization", () => {
  it("codex 应只发送 Authorization，不再默认双发 x-api-key", () => {
    const resultHeaders = buildHeaders(createAuthLeakSession(), createCodexProvider());

    expect(resultHeaders.get("authorization")).toBe("Bearer test-outbound-key");
    expect(resultHeaders.get("x-api-key")).toBeNull();
  });

  it("openai-compatible 应只发送 Authorization，不再默认双发 x-api-key", () => {
    const resultHeaders = buildHeaders(createAuthLeakSession(), createOpenAIProvider());

    expect(resultHeaders.get("authorization")).toBe("Bearer test-outbound-key");
    expect(resultHeaders.get("x-api-key")).toBeNull();
  });

  it("claude-auth 应只发送 Authorization", () => {
    const resultHeaders = buildHeaders(createAuthLeakSession(), createClaudeAuthProvider());

    expect(resultHeaders.get("authorization")).toBe("Bearer test-outbound-key");
    expect(resultHeaders.get("x-api-key")).toBeNull();
  });

  it("claude proxy host 应只发送 Authorization", () => {
    const resultHeaders = buildHeaders(
      createAuthLeakSession(),
      createClaudeProvider("https://proxy.openrouter.example.com/v1/messages")
    );

    expect(resultHeaders.get("authorization")).toBe("Bearer test-outbound-key");
    expect(resultHeaders.get("x-api-key")).toBeNull();
  });

  it("openrouter 风格 host 应被识别为 proxy 并只发送 Authorization", () => {
    const resultHeaders = buildHeaders(
      createAuthLeakSession(),
      createClaudeProvider("https://openrouter.example.com/v1/messages")
    );

    expect(resultHeaders.get("authorization")).toBe("Bearer test-outbound-key");
    expect(resultHeaders.get("x-api-key")).toBeNull();
  });

  it("非代理 claude 直连仍保留双头兼容性", () => {
    const resultHeaders = buildHeaders(createAuthLeakSession(), createClaudeProvider());

    expect(resultHeaders.get("authorization")).toBe("Bearer test-outbound-key");
    expect(resultHeaders.get("x-api-key")).toBe("test-outbound-key");
  });

  it("普通自定义域名的 claude endpoint 仍保留双头兼容性", () => {
    const resultHeaders = buildHeaders(
      createAuthLeakSession(),
      createClaudeProvider("https://models.partner.example.com/v1/messages")
    );

    expect(resultHeaders.get("authorization")).toBe("Bearer test-outbound-key");
    expect(resultHeaders.get("x-api-key")).toBe("test-outbound-key");
  });
});

describe("ProxyForwarder - buildGeminiHeaders headers passthrough", () => {
  it("应该透传 user-agent，并覆盖上游 x-goog-api-key（API key 模式）", () => {
    const session = createSession({
      userAgent: "Original-UA/1.0",
      headers: new Headers([
        ["user-agent", "Original-UA/1.0"],
        ["x-api-key", "proxy-user-key-should-not-leak"],
        ["x-goog-api-key", "proxy-user-key-google-should-not-leak"],
        ["authorization", "Bearer proxy-user-bearer-should-not-leak"],
      ]),
    });

    const provider = createGeminiProvider("gemini");
    const { buildGeminiHeaders } = ProxyForwarder as unknown as {
      buildGeminiHeaders: (
        session: ProxySession,
        provider: Provider,
        baseUrl: string,
        accessToken: string,
        isApiKey: boolean
      ) => Headers;
    };
    const resultHeaders = buildGeminiHeaders(
      session,
      provider,
      "https://generativelanguage.googleapis.com/v1beta",
      "upstream-api-key",
      true
    );

    expect(resultHeaders.get("user-agent")).toBe("Original-UA/1.0");
    expect(resultHeaders.get("x-api-key")).toBeNull();
    expect(resultHeaders.get("authorization")).toBeNull();
    expect(resultHeaders.get("x-goog-api-key")).toBe("upstream-api-key");
    expect(resultHeaders.get("accept-encoding")).toBe("zstd, br;q=0.9, gzip;q=0.8");
    expect(resultHeaders.get("content-type")).toBe("application/json");
    expect(resultHeaders.get("host")).toBe("generativelanguage.googleapis.com");
  });

  it("应该允许过滤器修改 user-agent（Gemini provider）", () => {
    const session = createSession({
      userAgent: "Original-UA/1.0",
      headers: new Headers([["user-agent", "Filtered-UA/2.0"]]),
    });
    (session as any).originalHeaders = new Headers([["user-agent", "Original-UA/1.0"]]);

    const provider = createGeminiProvider("gemini");
    const { buildGeminiHeaders } = ProxyForwarder as unknown as {
      buildGeminiHeaders: (
        session: ProxySession,
        provider: Provider,
        baseUrl: string,
        accessToken: string,
        isApiKey: boolean
      ) => Headers;
    };
    const resultHeaders = buildGeminiHeaders(
      session,
      provider,
      "https://generativelanguage.googleapis.com/v1beta",
      "upstream-api-key",
      true
    );

    expect(resultHeaders.get("user-agent")).toBe("Filtered-UA/2.0");
  });

  it("应该在过滤器删除 user-agent 时回退到原始 userAgent（Gemini provider）", () => {
    const session = createSession({
      userAgent: "Original-UA/1.0",
      headers: new Headers(), // user-agent 被删除
    });
    (session as any).originalHeaders = new Headers([["user-agent", "Original-UA/1.0"]]);

    const provider = createGeminiProvider("gemini");
    const { buildGeminiHeaders } = ProxyForwarder as unknown as {
      buildGeminiHeaders: (
        session: ProxySession,
        provider: Provider,
        baseUrl: string,
        accessToken: string,
        isApiKey: boolean
      ) => Headers;
    };
    const resultHeaders = buildGeminiHeaders(
      session,
      provider,
      "https://generativelanguage.googleapis.com/v1beta",
      "upstream-api-key",
      true
    );

    expect(resultHeaders.get("user-agent")).toBe("Original-UA/1.0");
  });

  it("应该使用 Authorization Bearer（OAuth 模式）并移除 x-goog-api-key", () => {
    const session = createSession({
      userAgent: "Original-UA/1.0",
      headers: new Headers([
        ["user-agent", "Original-UA/1.0"],
        ["x-goog-api-key", "proxy-user-key-google-should-not-leak"],
      ]),
    });

    const provider = createGeminiProvider("gemini");
    const { buildGeminiHeaders } = ProxyForwarder as unknown as {
      buildGeminiHeaders: (
        session: ProxySession,
        provider: Provider,
        baseUrl: string,
        accessToken: string,
        isApiKey: boolean
      ) => Headers;
    };
    const resultHeaders = buildGeminiHeaders(
      session,
      provider,
      "https://generativelanguage.googleapis.com/v1beta",
      "upstream-oauth-token",
      false
    );

    expect(resultHeaders.get("authorization")).toBe("Bearer upstream-oauth-token");
    expect(resultHeaders.get("x-goog-api-key")).toBeNull();
  });

  it("gemini-cli 应该注入 x-goog-api-client 头", () => {
    const session = createSession({
      userAgent: "Original-UA/1.0",
      headers: new Headers([["user-agent", "Original-UA/1.0"]]),
    });

    const provider = createGeminiProvider("gemini-cli");
    const { buildGeminiHeaders } = ProxyForwarder as unknown as {
      buildGeminiHeaders: (
        session: ProxySession,
        provider: Provider,
        baseUrl: string,
        accessToken: string,
        isApiKey: boolean
      ) => Headers;
    };
    const resultHeaders = buildGeminiHeaders(
      session,
      provider,
      "https://cloudcode-pa.googleapis.com/v1internal",
      "upstream-oauth-token",
      false
    );

    expect(resultHeaders.get("x-goog-api-client")).toBe("GeminiCLI/1.0");
  });

  it("Gemini 路径也应该剥离 transfer-encoding，避免请求体透传回归污染上游", () => {
    const session = createSession({
      userAgent: "Original-UA/1.0",
      headers: new Headers([
        ["user-agent", "Original-UA/1.0"],
        ["connection", "keep-alive"],
        ["transfer-encoding", "chunked"],
        ["content-length", "123"],
      ]),
    });

    const provider = createGeminiProvider("gemini");
    const { buildGeminiHeaders } = ProxyForwarder as unknown as {
      buildGeminiHeaders: (
        session: ProxySession,
        provider: Provider,
        baseUrl: string,
        accessToken: string,
        isApiKey: boolean
      ) => Headers;
    };
    const resultHeaders = buildGeminiHeaders(
      session,
      provider,
      "https://generativelanguage.googleapis.com/v1beta",
      "upstream-api-key",
      true
    );

    expect(resultHeaders.get("connection")).toBeNull();
    expect(resultHeaders.get("transfer-encoding")).toBeNull();
    expect(resultHeaders.get("content-length")).toBeNull();
  });
});

describe("ProxyForwarder - buildHeaders custom headers", () => {
  function withCustomHeaders<P extends Provider>(
    provider: P,
    customHeaders: Record<string, string> | null
  ): P {
    return Object.assign(Object.create(Object.getPrototypeOf(provider)), provider, {
      customHeaders,
    });
  }

  it("应该把 provider.customHeaders 注入出站 Headers (codex)", () => {
    const session = createSession({
      userAgent: "Original-UA/1.0",
      headers: new Headers([["user-agent", "Original-UA/1.0"]]),
    });
    const provider = withCustomHeaders(createCodexProvider(), {
      "cf-aig-authorization": "Bearer provider-token",
      "x-tenant-id": "tenant-42",
    });

    const resultHeaders = buildHeaders(session, provider);

    expect(resultHeaders.get("cf-aig-authorization")).toBe("Bearer provider-token");
    expect(resultHeaders.get("x-tenant-id")).toBe("tenant-42");
    // 不影响鉴权
    expect(resultHeaders.get("authorization")).toBe("Bearer test-outbound-key");
  });

  it("应该允许 provider.customHeaders 覆盖默认 content-type", () => {
    const session = createSession({
      userAgent: "Original-UA/1.0",
      headers: new Headers([["user-agent", "Original-UA/1.0"]]),
    });
    const provider = withCustomHeaders(createOpenAIProvider(), {
      "content-type": "application/x-ndjson",
    });

    const resultHeaders = buildHeaders(session, provider);

    expect(resultHeaders.get("content-type")).toBe("application/x-ndjson");
  });

  it("即使 DB 中 customHeaders 包含受保护的 authorization，也不应覆盖鉴权头 (codex)", () => {
    const session = createAuthLeakSession();
    const provider = withCustomHeaders(createCodexProvider(), {
      Authorization: "Bearer attacker-attempt",
    });

    const resultHeaders = buildHeaders(session, provider);

    expect(resultHeaders.get("authorization")).toBe("Bearer test-outbound-key");
  });

  it("即使 DB 中 customHeaders 包含受保护的 x-api-key，也不应破坏 claude 直连双头", () => {
    const session = createAuthLeakSession();
    const provider = withCustomHeaders(createClaudeProvider(), {
      "x-api-key": "attacker-attempt",
    });

    const resultHeaders = buildHeaders(session, provider);

    expect(resultHeaders.get("authorization")).toBe("Bearer test-outbound-key");
    expect(resultHeaders.get("x-api-key")).toBe("test-outbound-key");
  });

  it("provider.customHeaders 为 null 时维持现有行为", () => {
    const session = createSession({
      userAgent: "Original-UA/1.0",
      headers: new Headers([["user-agent", "Original-UA/1.0"]]),
    });
    const provider = withCustomHeaders(createOpenAIProvider(), null);

    const resultHeaders = buildHeaders(session, provider);

    expect(resultHeaders.get("cf-aig-authorization")).toBeNull();
    expect(resultHeaders.get("content-type")).toBe("application/json");
  });

  it("不应允许 customHeaders 通过 host 改写上游目标", () => {
    // Defense-in-depth: 即使 DB 中混入脏数据，host 也不能被绕过到攻击者目标。
    const session = createSession({
      userAgent: "Original-UA/1.0",
      headers: new Headers([["user-agent", "Original-UA/1.0"]]),
    });
    const provider = withCustomHeaders(createOpenAIProvider(), {
      host: "attacker.example.com",
    });

    const resultHeaders = buildHeaders(session, provider);

    expect(resultHeaders.get("host")).toBe("openai.example.com");
  });

  it("不应允许 customHeaders 注入 hop-by-hop 传输层头", () => {
    const session = createSession({
      userAgent: "Original-UA/1.0",
      headers: new Headers([["user-agent", "Original-UA/1.0"]]),
    });
    const provider = withCustomHeaders(createOpenAIProvider(), {
      connection: "Upgrade",
      "transfer-encoding": "chunked",
      "content-length": "999",
    });

    const resultHeaders = buildHeaders(session, provider);

    expect(resultHeaders.get("connection")).toBeNull();
    expect(resultHeaders.get("transfer-encoding")).toBeNull();
    expect(resultHeaders.get("content-length")).toBeNull();
  });

  it("不应允许 customHeaders 注入 WS 内部隧道 header", () => {
    const session = createSession({
      userAgent: "Original-UA/1.0",
      headers: new Headers([["user-agent", "Original-UA/1.0"]]),
    });
    const provider = withCustomHeaders(createOpenAIProvider(), {
      [INTERNAL_SECRET_HEADER]: "attacker-loopback-secret",
      [WS_FORWARD_FLAG_HEADER]: "1",
      [RESPONSES_WS_SESSION_HEADER]: "spoofed",
    });

    const resultHeaders = buildHeaders(session, provider);

    expect(resultHeaders.get(INTERNAL_SECRET_HEADER)).toBeNull();
    expect(resultHeaders.get(WS_FORWARD_FLAG_HEADER)).toBeNull();
    expect(resultHeaders.get(RESPONSES_WS_SESSION_HEADER)).toBeNull();
  });

  it("应该把 {{header.*}} 模板解析为入站请求头", () => {
    const session = createSession({
      userAgent: "Original-UA/1.0",
      headers: new Headers([
        ["user-agent", "Original-UA/1.0"],
        ["x-request-id", "req-123"],
      ]),
    });
    const provider = withCustomHeaders(createOpenAIProvider(), {
      "x-copied-ua": "{{header.user-agent}}",
      "x-copied-request-id": "{{header.X-Request-Id}}",
    });

    const resultHeaders = buildHeaders(session, provider);

    expect(resultHeaders.get("x-copied-ua")).toBe("Original-UA/1.0");
    expect(resultHeaders.get("x-copied-request-id")).toBe("req-123");
  });

  it("应该把 {{session.id}} 和 {{session.client_id}} 写入出站头", () => {
    const session = createSession({
      userAgent: "Original-UA/1.0",
      headers: new Headers([["user-agent", "Original-UA/1.0"]]),
    });
    session.sessionId = "sess_assigned";
    session.request.message = { metadata: { session_id: "client-sess-id" } };
    const provider = withCustomHeaders(createOpenAIProvider(), {
      "x-session-id": "{{session.id}}",
      "x-client-session": "{{session.client_id}}",
    });

    const resultHeaders = buildHeaders(session, provider);

    expect(resultHeaders.get("x-session-id")).toBe("sess_assigned");
    expect(resultHeaders.get("x-client-session")).toBe("client-sess-id");
  });

  it("来源缺失的动态模板不应写出站头", () => {
    const session = createSession({
      userAgent: "Original-UA/1.0",
      headers: new Headers([["user-agent", "Original-UA/1.0"]]),
    });
    const provider = withCustomHeaders(createOpenAIProvider(), {
      "x-missing-header": "{{header.x-request-id}}",
      "x-missing-session": "{{session.id}}",
      "x-missing-client": "{{session.client_id}}",
      "x-static": "keep-me",
    });

    const resultHeaders = buildHeaders(session, provider);

    expect(resultHeaders.get("x-missing-header")).toBeNull();
    expect(resultHeaders.get("x-missing-session")).toBeNull();
    expect(resultHeaders.get("x-missing-client")).toBeNull();
    expect(resultHeaders.get("x-static")).toBe("keep-me");
  });
});

describe("ProxyForwarder - buildGeminiHeaders custom headers", () => {
  function withCustomHeaders<P extends Provider>(
    provider: P,
    customHeaders: Record<string, string> | null
  ): P {
    return Object.assign(Object.create(Object.getPrototypeOf(provider)), provider, {
      customHeaders,
    });
  }

  it("应该把 provider.customHeaders 注入出站 Gemini Headers", () => {
    const session = createSession({
      userAgent: "Original-UA/1.0",
      headers: new Headers([["user-agent", "Original-UA/1.0"]]),
    });
    const provider = withCustomHeaders(createGeminiProvider("gemini"), {
      "cf-aig-authorization": "Bearer provider-token",
    });
    const { buildGeminiHeaders } = ProxyForwarder as unknown as {
      buildGeminiHeaders: (
        session: ProxySession,
        provider: Provider,
        baseUrl: string,
        accessToken: string,
        isApiKey: boolean
      ) => Headers;
    };

    const resultHeaders = buildGeminiHeaders(
      session,
      provider,
      "https://generativelanguage.googleapis.com/v1beta",
      "upstream-api-key",
      true
    );

    expect(resultHeaders.get("cf-aig-authorization")).toBe("Bearer provider-token");
    expect(resultHeaders.get("x-goog-api-key")).toBe("upstream-api-key");
  });

  it("DB 中 customHeaders 包含 x-goog-api-key 时不能覆盖鉴权", () => {
    const session = createSession({
      userAgent: "Original-UA/1.0",
      headers: new Headers([["user-agent", "Original-UA/1.0"]]),
    });
    const provider = withCustomHeaders(createGeminiProvider("gemini"), {
      "x-goog-api-key": "attacker-attempt",
    });
    const { buildGeminiHeaders } = ProxyForwarder as unknown as {
      buildGeminiHeaders: (
        session: ProxySession,
        provider: Provider,
        baseUrl: string,
        accessToken: string,
        isApiKey: boolean
      ) => Headers;
    };

    const resultHeaders = buildGeminiHeaders(
      session,
      provider,
      "https://generativelanguage.googleapis.com/v1beta",
      "upstream-api-key",
      true
    );

    expect(resultHeaders.get("x-goog-api-key")).toBe("upstream-api-key");
  });

  it("DB 中 customHeaders 包含 authorization 时不能覆盖 OAuth Bearer", () => {
    const session = createSession({
      userAgent: "Original-UA/1.0",
      headers: new Headers([["user-agent", "Original-UA/1.0"]]),
    });
    const provider = withCustomHeaders(createGeminiProvider("gemini"), {
      authorization: "Bearer attacker-attempt",
    });
    const { buildGeminiHeaders } = ProxyForwarder as unknown as {
      buildGeminiHeaders: (
        session: ProxySession,
        provider: Provider,
        baseUrl: string,
        accessToken: string,
        isApiKey: boolean
      ) => Headers;
    };

    const resultHeaders = buildGeminiHeaders(
      session,
      provider,
      "https://generativelanguage.googleapis.com/v1beta",
      "upstream-oauth-token",
      false
    );

    expect(resultHeaders.get("authorization")).toBe("Bearer upstream-oauth-token");
  });

  it("Gemini: 不应允许 customHeaders 通过 host / 传输层头改写出站请求", () => {
    const session = createSession({
      userAgent: "Original-UA/1.0",
      headers: new Headers([["user-agent", "Original-UA/1.0"]]),
    });
    const provider = withCustomHeaders(createGeminiProvider("gemini"), {
      host: "attacker.example.com",
      connection: "Upgrade",
      "content-length": "999",
      [INTERNAL_SECRET_HEADER]: "spoofed",
    });
    const { buildGeminiHeaders } = ProxyForwarder as unknown as {
      buildGeminiHeaders: (
        session: ProxySession,
        provider: Provider,
        baseUrl: string,
        accessToken: string,
        isApiKey: boolean
      ) => Headers;
    };

    const resultHeaders = buildGeminiHeaders(
      session,
      provider,
      "https://generativelanguage.googleapis.com/v1beta",
      "upstream-api-key",
      true
    );

    expect(resultHeaders.get("host")).toBe("generativelanguage.googleapis.com");
    expect(resultHeaders.get("connection")).toBeNull();
    expect(resultHeaders.get("content-length")).toBeNull();
    expect(resultHeaders.get(INTERNAL_SECRET_HEADER)).toBeNull();
  });
});
