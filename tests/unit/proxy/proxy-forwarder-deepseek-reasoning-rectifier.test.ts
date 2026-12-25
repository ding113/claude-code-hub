import { beforeEach, describe, expect, it, vi } from "vitest";
import { resolveEndpointPolicy } from "@/app/v1/_lib/proxy/endpoint-policy";
import { ProxyForwarder } from "@/app/v1/_lib/proxy/forwarder";
import { ProxySession } from "@/app/v1/_lib/proxy/session";
import { requestFilterEngine } from "@/lib/request-filter-engine";
import type { Provider } from "@/types/provider";

const mocks = vi.hoisted(() => ({
  getCachedSystemSettings: vi.fn(async () => ({
    enableDeepSeekResponsesReasoningRectifier: true,
    enableHighConcurrencyMode: false,
  })),
}));

vi.mock("@/lib/config", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/lib/config")>();
  return {
    ...actual,
    getCachedSystemSettings: mocks.getCachedSystemSettings,
    isHttp2Enabled: vi.fn(async () => false),
  };
});

vi.mock("@/lib/logger", () => ({
  logger: {
    debug: vi.fn(),
    error: vi.fn(),
    info: vi.fn(),
    trace: vi.fn(),
    warn: vi.fn(),
    fatal: vi.fn(),
  },
}));

vi.mock("@/lib/request-filter-engine", () => ({
  requestFilterEngine: {
    applyFinal: vi.fn(async () => {}),
    needsFullBody: vi.fn(async () => false),
  },
}));

function createProvider(url = "https://api.deepseek.com"): Provider {
  return {
    id: 86,
    name: "deepseek",
    providerType: "codex",
    url,
    key: "upstream-key",
    preserveClientIp: false,
    priority: 0,
    costMultiplier: 1,
    maxRetryAttempts: 1,
    mcpPassthroughType: "none",
    codexReasoningEffortPreference: "inherit",
    codexReasoningSummaryPreference: "inherit",
    codexTextVerbosityPreference: "inherit",
    codexParallelToolCallsPreference: "inherit",
    codexImageGenerationPreference: "inherit",
    codexServiceTierPreference: "inherit",
    proxyUrl: null,
  } as unknown as Provider;
}

function createSession(input: unknown[]): ProxySession {
  const headers = new Headers({
    "content-type": "application/json",
    authorization: "Bearer proxy-user-key",
  });
  const session = Object.create(ProxySession.prototype);

  Object.assign(session, {
    startTime: Date.now(),
    method: "POST",
    requestUrl: new URL("https://proxy.example.com/v1/responses"),
    headers,
    originalHeaders: new Headers(headers),
    headerLog: JSON.stringify(Object.fromEntries(headers.entries())),
    request: {
      model: "deepseek-flash",
      log: "",
      message: {
        model: "deepseek-flash",
        reasoning: { effort: "high" },
        input,
      },
    },
    userAgent: "deepseek-harness/0.3.0-rc.3",
    context: null,
    clientAbortSignal: null,
    userName: "test-user",
    authState: { success: true, user: null, key: null, apiKey: null },
    provider: null,
    messageContext: null,
    sessionId: null,
    requestSequence: 1,
    originalFormat: "response",
    providerType: null,
    originalModelName: null,
    originalUrlPathname: null,
    providerChain: [],
    cacheTtlResolved: null,
    context1mApplied: false,
    cachedPriceData: undefined,
    cachedBillingModelSource: undefined,
    forwardedRequestBody: null,
    specialSettings: [],
    endpointPolicy: resolveEndpointPolicy("/v1/responses"),
    highConcurrencyModeEnabled: false,
    setHighConcurrencyModeEnabled(enabled: boolean) {
      this.highConcurrencyModeEnabled = enabled;
    },
    shouldPersistSessionDebugArtifacts: () => false,
    shouldTrackSessionObservability: () => false,
    setCacheTtlResolved: vi.fn(),
    getCacheTtlResolved: vi.fn(() => null),
    getCurrentModel: vi.fn(() => "deepseek-flash"),
    clientRequestsContext1m: vi.fn(() => false),
    setContext1mApplied: vi.fn(),
    getContext1mApplied: vi.fn(() => false),
    getGroupCostMultiplier: vi.fn(() => 1),
    getEndpointPolicy: vi.fn(() => resolveEndpointPolicy("/v1/responses")),
    isHeaderModified: vi.fn(() => false),
  });

  return session as ProxySession;
}

function okResponse(): Response {
  return new Response(
    JSON.stringify({ id: "resp_ok", object: "response", status: "completed", output: [] }),
    { status: 200, headers: { "content-type": "application/json" } }
  );
}

describe("ProxyForwarder - DeepSeek Responses reasoning rectifier", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    mocks.getCachedSystemSettings.mockResolvedValue({
      enableDeepSeekResponsesReasoningRectifier: true,
      enableHighConcurrencyMode: false,
    });
  });

  it("rewrites the outgoing DeepSeek body with a plaintext reasoning placeholder before tool calls", async () => {
    const session = createSession([
      { type: "message", role: "user", content: "check" },
      { type: "function_call", call_id: "c1", name: "probe", arguments: "{}" },
      { type: "function_call_output", call_id: "c1", output: "7" },
      { type: "message", role: "assistant", content: "7" },
    ]);
    const provider = createProvider();
    let capturedBody: string | null = null;

    vi.spyOn(ProxyForwarder as never, "fetchWithoutAutoDecode").mockImplementationOnce(
      async (_url: string, init: { body?: unknown }) => {
        if (typeof init.body === "string") capturedBody = init.body;
        return okResponse();
      }
    );

    const { doForward } = ProxyForwarder as unknown as {
      doForward: (session: ProxySession, provider: Provider, baseUrl: string) => Promise<Response>;
    };
    const response = await doForward(session, provider, provider.url);

    expect(response.status).toBe(200);
    expect(capturedBody).not.toBeNull();
    const sent = JSON.parse(capturedBody!) as { input: unknown[] };
    expect(sent.input).toEqual([
      { type: "message", role: "user", content: "check" },
      {
        type: "reasoning",
        summary: [],
        content: [{ type: "reasoning_text", text: " " }],
      },
      { type: "function_call", call_id: "c1", name: "probe", arguments: "{}" },
      { type: "function_call_output", call_id: "c1", output: "7" },
      { type: "message", role: "assistant", content: "7" },
    ]);
    expect(session.getSpecialSettings()).toEqual(
      expect.arrayContaining([
        expect.objectContaining({
          type: "deepseek_responses_reasoning_rectifier",
          hit: true,
          insertedReasoningItems: 1,
        }),
      ])
    );
  });

  it("does not rewrite non-official DeepSeek-compatible gateways", async () => {
    const session = createSession([
      { type: "message", role: "user", content: "check" },
      { type: "function_call", call_id: "c1", name: "probe", arguments: "{}" },
      { type: "function_call_output", call_id: "c1", output: "7" },
    ]);
    const provider = createProvider("https://gateway.example.com");
    let capturedBody: string | null = null;

    vi.spyOn(ProxyForwarder as never, "fetchWithoutAutoDecode").mockImplementationOnce(
      async (_url: string, init: { body?: unknown }) => {
        if (typeof init.body === "string") capturedBody = init.body;
        return okResponse();
      }
    );

    const { doForward } = ProxyForwarder as unknown as {
      doForward: (session: ProxySession, provider: Provider, baseUrl: string) => Promise<Response>;
    };
    await doForward(session, provider, provider.url);

    const sent = JSON.parse(capturedBody!) as { input: unknown[] };
    expect(sent.input).toHaveLength(3);
    expect((sent.input[1] as { type: string }).type).toBe("function_call");
    expect(
      session
        .getSpecialSettings()
        ?.some((setting) => setting.type === "deepseek_responses_reasoning_rectifier") ?? false
    ).toBe(false);
  });

  it("leaves the body untouched when the system setting is disabled", async () => {
    mocks.getCachedSystemSettings.mockResolvedValue({
      enableDeepSeekResponsesReasoningRectifier: false,
      enableHighConcurrencyMode: false,
    });
    const originalInput = [
      { type: "message", role: "user", content: "check" },
      { type: "function_call", call_id: "c1", name: "probe", arguments: "{}" },
      { type: "function_call_output", call_id: "c1", output: "7" },
    ];
    const session = createSession(originalInput);
    const provider = createProvider();
    let capturedBody: string | null = null;

    vi.spyOn(ProxyForwarder as never, "fetchWithoutAutoDecode").mockImplementationOnce(
      async (_url: string, init: { body?: unknown }) => {
        if (typeof init.body === "string") capturedBody = init.body;
        return okResponse();
      }
    );

    const { doForward } = ProxyForwarder as unknown as {
      doForward: (session: ProxySession, provider: Provider, baseUrl: string) => Promise<Response>;
    };
    await doForward(session, provider, provider.url);

    const sent = JSON.parse(capturedBody!) as { input: unknown[] };
    expect(sent.input).toEqual(originalInput);
    expect(
      session
        .getSpecialSettings()
        ?.some((setting) => setting.type === "deepseek_responses_reasoning_rectifier") ?? false
    ).toBe(false);
  });

  it("records proactive rectification audit on the parent session for shadow attempts", async () => {
    const shadow = createSession([
      { type: "message", role: "user", content: "check" },
      { type: "function_call", call_id: "c1", name: "probe", arguments: "{}" },
      { type: "function_call_output", call_id: "c1", output: "7" },
    ]);
    const parent = createSession([{ type: "message", role: "user", content: "check" }]);
    const provider = createProvider();

    vi.spyOn(ProxyForwarder as never, "fetchWithoutAutoDecode").mockImplementationOnce(async () =>
      okResponse()
    );

    const { doForwardPrepared } = ProxyForwarder as unknown as {
      doForwardPrepared: (
        session: ProxySession,
        provider: Provider,
        baseUrl: string,
        endpointAudit?: undefined,
        attemptNumber?: number,
        deferDetailSnapshotPersistence?: boolean,
        externalAbortSignal?: undefined,
        onUpstreamDispatch?: undefined,
        onLocalAdmissionWait?: undefined,
        onRequestPrepared?: undefined,
        auditSession?: ProxySession
      ) => Promise<Response>;
    };
    const response = await doForwardPrepared(
      shadow,
      provider,
      provider.url,
      undefined,
      1,
      false,
      undefined,
      undefined,
      undefined,
      undefined,
      parent
    );

    expect(response.status).toBe(200);
    expect(parent.getSpecialSettings()).toEqual(
      expect.arrayContaining([
        expect.objectContaining({
          type: "deepseek_responses_reasoning_rectifier",
          hit: true,
          insertedReasoningItems: 1,
        }),
      ])
    );
    expect(shadow.getSpecialSettings()).toEqual(
      expect.arrayContaining([
        expect.objectContaining({ type: "deepseek_responses_reasoning_rectifier", hit: true }),
      ])
    );
  });

  it("skips proactive repair when the final filter disables thinking despite provider preference", async () => {
    const session = createSession([
      { type: "message", role: "user", content: "check" },
      { type: "function_call", call_id: "c1", name: "probe", arguments: "{}" },
      { type: "function_call_output", call_id: "c1", output: "7" },
    ]);
    const provider = { ...createProvider(), codexReasoningEffortPreference: "high" } as Provider;
    vi.mocked(requestFilterEngine.applyFinal).mockImplementationOnce(async (_session, message) => {
      (message as Record<string, unknown>).reasoning = { effort: "none" };
    });
    let capturedBody: string | null = null;

    vi.spyOn(ProxyForwarder as never, "fetchWithoutAutoDecode").mockImplementationOnce(
      async (_url: string, init: { body?: unknown }) => {
        if (typeof init.body === "string") capturedBody = init.body;
        return okResponse();
      }
    );

    const { doForward } = ProxyForwarder as unknown as {
      doForward: (session: ProxySession, provider: Provider, baseUrl: string) => Promise<Response>;
    };
    await doForward(session, provider, provider.url);

    const sent = JSON.parse(capturedBody!) as {
      input: Array<{ type?: string }>;
      reasoning?: unknown;
    };
    expect(sent.reasoning).toEqual({ effort: "none" });
    expect(sent.input[1]?.type).toBe("function_call");
    expect(
      session
        .getSpecialSettings()
        ?.some((setting) => setting.type === "deepseek_responses_reasoning_rectifier") ?? false
    ).toBe(false);
  });

  it("repairs when the final filter enables thinking despite provider preference none", async () => {
    const session = createSession([
      { type: "message", role: "user", content: "check" },
      { type: "function_call", call_id: "c1", name: "probe", arguments: "{}" },
      { type: "function_call_output", call_id: "c1", output: "7" },
    ]);
    const provider = { ...createProvider(), codexReasoningEffortPreference: "none" } as Provider;
    vi.mocked(requestFilterEngine.applyFinal).mockImplementationOnce(async (_session, message) => {
      (message as Record<string, unknown>).reasoning = { effort: "high" };
    });
    let capturedBody: string | null = null;

    vi.spyOn(ProxyForwarder as never, "fetchWithoutAutoDecode").mockImplementationOnce(
      async (_url: string, init: { body?: unknown }) => {
        if (typeof init.body === "string") capturedBody = init.body;
        return okResponse();
      }
    );

    const { doForward } = ProxyForwarder as unknown as {
      doForward: (session: ProxySession, provider: Provider, baseUrl: string) => Promise<Response>;
    };
    await doForward(session, provider, provider.url);

    const sent = JSON.parse(capturedBody!) as {
      input: Array<{ type?: string }>;
      reasoning?: unknown;
    };
    expect(sent.reasoning).toEqual({ effort: "high" });
    expect(sent.input[1]).toEqual({
      type: "reasoning",
      summary: [],
      content: [{ type: "reasoning_text", text: " " }],
    });
    expect(sent.input[2]?.type).toBe("function_call");
    expect(session.getSpecialSettings()).toEqual(
      expect.arrayContaining([
        expect.objectContaining({
          type: "deepseek_responses_reasoning_rectifier",
          insertedReasoningItems: 1,
        }),
      ])
    );
  });
});
