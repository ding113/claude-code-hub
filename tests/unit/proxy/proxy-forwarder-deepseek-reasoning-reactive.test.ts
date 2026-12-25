import { beforeEach, describe, expect, test, vi } from "vitest";

const mocks = vi.hoisted(() => ({
  getCachedSystemSettings: vi.fn(async () => ({
    enableDeepSeekResponsesReasoningRectifier: true,
    enableHighConcurrencyMode: false,
  })),
  recordSuccess: vi.fn(),
  recordFailure: vi.fn(async () => {}),
  getCircuitState: vi.fn(() => "closed"),
  getProviderHealthInfo: vi.fn(async () => ({
    health: { failureCount: 0 },
    config: { failureThreshold: 3 },
  })),
  updateMessageRequestDetails: vi.fn(async () => {}),
  storeSessionSpecialSettings: vi.fn(async () => {}),
  updateSessionBindingSmart: vi.fn(async () => ({
    updated: true,
    reason: "first_success",
    details: "mocked",
  })),
  updateSessionProvider: vi.fn(async () => {}),
}));

vi.mock("@/lib/config", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/lib/config")>();
  return {
    ...actual,
    isHttp2Enabled: vi.fn(async () => false),
    getCachedSystemSettings: mocks.getCachedSystemSettings,
  };
});

vi.mock("@/lib/circuit-breaker", () => ({
  getCircuitState: mocks.getCircuitState,
  getProviderHealthInfo: mocks.getProviderHealthInfo,
  recordFailure: mocks.recordFailure,
  recordSuccess: mocks.recordSuccess,
}));

vi.mock("@/repository/message", () => ({
  updateMessageRequestDetails: mocks.updateMessageRequestDetails,
}));

vi.mock("@/lib/session-manager", () => ({
  SessionManager: {
    storeSessionSpecialSettings: mocks.storeSessionSpecialSettings,
    updateSessionBindingSmart: mocks.updateSessionBindingSmart,
    updateSessionProvider: mocks.updateSessionProvider,
  },
}));

import { ProxyError } from "@/app/v1/_lib/proxy/errors";
import { ProxyForwarder } from "@/app/v1/_lib/proxy/forwarder";
import { ProxySession } from "@/app/v1/_lib/proxy/session";
import type { Provider } from "@/types/provider";

const DEEPSEEK_REASONING_ERROR =
  'Provider returned 400: Bad Request | Upstream: {"error":{"message":"The reasoning_text in the thinking mode must be passed back to the API.","type":"invalid_request_error","param":null,"code":"invalid_request_error"}}';

function createSession(): ProxySession {
  const headers = new Headers({ "content-type": "application/json" });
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
        input: [
          { type: "message", role: "user", content: "check" },
          { type: "function_call", call_id: "c1", name: "probe", arguments: "{}" },
          { type: "function_call_output", call_id: "c1", output: "7" },
          { type: "message", role: "assistant", content: "7" },
        ],
      },
    },
    userAgent: "deepseek-harness/0.3.0-rc.3",
    context: null,
    clientAbortSignal: null,
    userName: "test-user",
    authState: { success: true, user: null, key: null, apiKey: null },
    provider: null,
    messageContext: { id: 123, createdAt: new Date(), user: { id: 1 }, key: {}, apiKey: "k" },
    sessionId: null,
    requestSequence: 1,
    originalFormat: "response",
    providerType: null,
    originalModelName: null,
    originalUrlPathname: null,
    providerChain: [],
    cacheTtlResolved: null,
    context1mApplied: false,
    specialSettings: [],
    cachedPriceData: undefined,
    cachedBillingModelSource: undefined,
    highConcurrencyModeEnabled: false,
    isHeaderModified: () => false,
    setHighConcurrencyModeEnabled(enabled: boolean) {
      this.highConcurrencyModeEnabled = enabled;
    },
    shouldPersistSessionDebugArtifacts() {
      return !this.highConcurrencyModeEnabled;
    },
    shouldTrackSessionObservability() {
      return !this.highConcurrencyModeEnabled;
    },
  });

  return session as ProxySession;
}

function createDeepSeekProvider(
  url = "https://api.deepseek.com",
  effortPreference = "inherit"
): Provider {
  return {
    id: 86,
    name: "deepseek",
    providerType: "codex",
    url,
    key: "k",
    preserveClientIp: false,
    priority: 0,
    maxRetryAttempts: 1,
    codexReasoningEffortPreference: effortPreference,
  } as unknown as Provider;
}

function okResponse(): Response {
  const body = JSON.stringify({
    id: "resp_ok",
    object: "response",
    status: "completed",
    output: [],
  });
  return new Response(body, {
    status: 200,
    headers: { "content-type": "application/json", "content-length": String(body.length) },
  });
}

describe("ProxyForwarder - DeepSeek Responses reactive rectifier", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    mocks.getCachedSystemSettings.mockResolvedValue({
      enableDeepSeekResponsesReasoningRectifier: true,
      enableHighConcurrencyMode: false,
    });
  });

  test("rectifies and retries once when official DeepSeek returns reasoning_text 400", async () => {
    const session = createSession();
    session.setProvider(createDeepSeekProvider());
    const doForward = vi.spyOn(ProxyForwarder as any, "doForward");

    doForward.mockImplementationOnce(async () => {
      throw new ProxyError(DEEPSEEK_REASONING_ERROR, 400, {
        body: "",
        providerId: 86,
        providerName: "deepseek",
      });
    });
    doForward.mockImplementationOnce(async (s: ProxySession) => {
      const input = (s.request.message as Record<string, unknown>).input as Array<{
        type?: string;
      }>;
      expect(input[1]).toEqual({
        type: "reasoning",
        summary: [],
        content: [{ type: "reasoning_text", text: " " }],
      });
      expect(input[2]?.type).toBe("function_call");
      return okResponse();
    });

    const response = await ProxyForwarder.send(session);

    expect(response.status).toBe(200);
    expect(doForward).toHaveBeenCalledTimes(2);
    const special = JSON.stringify(session.getSpecialSettings() ?? []);
    expect(special).toContain("deepseek_responses_reasoning_rectifier");
    expect(special).toContain('"insertedReasoningItems":1');
  });

  test("does not retry when the system setting is disabled", async () => {
    mocks.getCachedSystemSettings.mockResolvedValue({
      enableDeepSeekResponsesReasoningRectifier: false,
      enableHighConcurrencyMode: false,
    });
    const session = createSession();
    session.setProvider(createDeepSeekProvider());
    const doForward = vi.spyOn(ProxyForwarder as any, "doForward");
    doForward.mockImplementation(async (s: ProxySession) => {
      const input = (s.request.message as Record<string, unknown>).input as Array<{
        type?: string;
      }>;
      expect(input[1]?.type).toBe("function_call");
      throw new ProxyError(DEEPSEEK_REASONING_ERROR, 400, {
        body: "",
        providerId: 86,
        providerName: "deepseek",
      });
    });

    await expect(ProxyForwarder.send(session)).rejects.toThrow();

    expect(doForward.mock.calls.length).toBeGreaterThanOrEqual(1);
    expect(JSON.stringify(session.getSpecialSettings() ?? [])).not.toContain(
      "deepseek_responses_reasoning_rectifier"
    );
  });

  test("does not retry non-official DeepSeek-compatible gateways", async () => {
    const session = createSession();
    session.setProvider(createDeepSeekProvider("https://gateway.example.com"));
    const doForward = vi.spyOn(ProxyForwarder as any, "doForward");
    doForward.mockImplementation(async (s: ProxySession) => {
      const input = (s.request.message as Record<string, unknown>).input as Array<{
        type?: string;
      }>;
      expect(input[1]?.type).toBe("function_call");
      throw new ProxyError(DEEPSEEK_REASONING_ERROR, 400, {
        body: "",
        providerId: 86,
        providerName: "deepseek",
      });
    });

    await expect(ProxyForwarder.send(session)).rejects.toThrow();

    expect(doForward.mock.calls.length).toBeGreaterThanOrEqual(1);
    expect(JSON.stringify(session.getSpecialSettings() ?? [])).not.toContain(
      "deepseek_responses_reasoning_rectifier"
    );
  });

  test("repairs the history when the official reasoning_text error proves thinking mode was active", async () => {
    const session = createSession();
    session.setProvider(createDeepSeekProvider("https://api.deepseek.com", "none"));
    const doForward = vi.spyOn(ProxyForwarder as any, "doForward");
    doForward.mockImplementationOnce(async () => {
      throw new ProxyError(DEEPSEEK_REASONING_ERROR, 400, {
        body: "",
        providerId: 86,
        providerName: "deepseek",
      });
    });
    doForward.mockImplementationOnce(async (s: ProxySession) => {
      const input = (s.request.message as Record<string, unknown>).input as Array<{
        type?: string;
      }>;
      expect(input[1]?.type).toBe("reasoning");
      expect(input[2]?.type).toBe("function_call");
      return okResponse();
    });

    const response = await ProxyForwarder.send(session);

    expect(response.status).toBe(200);
    expect(doForward).toHaveBeenCalledTimes(2);
    const special = JSON.stringify(session.getSpecialSettings() ?? []);
    expect(special).toContain("deepseek_responses_reasoning_rectifier");
    expect(special).toContain('"insertedReasoningItems":1');
  });

  test("does not intercept a 503 whose body merely contains reasoning_text wording", async () => {
    const session = createSession();
    session.setProvider(createDeepSeekProvider());
    const doForward = vi.spyOn(ProxyForwarder as any, "doForward");
    doForward.mockImplementation(async (s: ProxySession) => {
      const input = (s.request.message as Record<string, unknown>).input as Array<{
        type?: string;
      }>;
      expect(input[1]?.type).toBe("function_call");
      throw new ProxyError(DEEPSEEK_REASONING_ERROR, 503, {
        body: "",
        providerId: 86,
        providerName: "deepseek",
      });
    });

    await expect(ProxyForwarder.send(session)).rejects.toThrow();

    expect(doForward.mock.calls.length).toBeGreaterThanOrEqual(1);
    expect(JSON.stringify(session.getSpecialSettings() ?? [])).not.toContain(
      "deepseek_responses_reasoning_rectifier"
    );
  });

  test("does not intercept synthetic or inferred 400 errors", async () => {
    const session = createSession();
    session.setProvider(createDeepSeekProvider());
    const doForward = vi.spyOn(ProxyForwarder as any, "doForward");
    doForward.mockImplementation(async (s: ProxySession) => {
      const input = (s.request.message as Record<string, unknown>).input as Array<{
        type?: string;
      }>;
      expect(input[1]?.type).toBe("function_call");
      throw new ProxyError(DEEPSEEK_REASONING_ERROR, 400, {
        body: "",
        providerId: 86,
        providerName: "deepseek",
        statusCodeInferred: true,
        isSyntheticFake200: true,
      });
    });

    await expect(ProxyForwarder.send(session)).rejects.toThrow();

    expect(doForward.mock.calls.length).toBeGreaterThanOrEqual(1);
    expect(JSON.stringify(session.getSpecialSettings() ?? [])).not.toContain(
      "deepseek_responses_reasoning_rectifier"
    );
  });
});
