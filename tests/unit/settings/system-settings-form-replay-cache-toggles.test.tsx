import fs from "node:fs";
import path from "node:path";
import type { ReactNode } from "react";
import { act } from "react";
import { createRoot } from "react-dom/client";
import { NextIntlClientProvider } from "next-intl";
import { beforeEach, describe, expect, test, vi } from "vitest";
import { SystemSettingsForm } from "@/app/[locale]/settings/config/_components/system-settings-form";
import type { SystemSettings } from "@/types/system-config";

vi.mock("next/navigation", () => ({
  useRouter: () => ({ refresh: vi.fn() }),
}));

const systemConfigActionMocks = vi.hoisted(() => ({
  saveSystemSettings: vi.fn(async () => ({ ok: true })),
}));
vi.mock("@/actions/system-config", () => systemConfigActionMocks);

const requestFiltersActionMocks = vi.hoisted(() => ({
  getDistinctProviderGroupsAction: vi.fn(async () => ({ ok: true, data: [] })),
}));
vi.mock("@/actions/request-filters", () => requestFiltersActionMocks);

const sonnerMocks = vi.hoisted(() => ({
  toast: {
    success: vi.fn(),
    error: vi.fn(),
    warning: vi.fn(),
  },
}));
vi.mock("sonner", () => sonnerMocks);

const baseSettings = {
  siteTitle: "CC Hub",
  allowGlobalUsageView: true,
  currencyDisplay: "USD",
  billingModelSource: "original",
  codexPriorityBillingSource: "requested",
  timezone: "UTC",
  verboseProviderError: false,
  passThroughUpstreamErrorMessage: true,
  enableHttp2: true,
  enableHighConcurrencyMode: false,
  interceptAnthropicWarmupRequests: false,
  enableThinkingSignatureRectifier: true,
  enableThinkingBudgetRectifier: true,
  enableBillingHeaderRectifier: true,
  enableResponseInputRectifier: true,
  enableDeepSeekResponsesReasoningRectifier: true,
  enableCodexSessionIdCompletion: true,
  enableClaudeMetadataUserIdInjection: true,
  enableResponseFixer: true,
  allowNonConversationEndpointProviderFallback: true,
  fakeStreamingWhitelist: [],
  responseFixerConfig: {
    fixEncoding: true,
    fixSseFormat: true,
    fixTruncatedJson: true,
  },
  quotaDbRefreshIntervalSeconds: 10,
  quotaLeasePercent5h: 0.05,
  quotaLeasePercentDaily: 0.05,
  quotaLeasePercentWeekly: 0.05,
  quotaLeasePercentMonthly: 0.05,
  quotaLeaseCapUsd: null,
  ipGeoLookupEnabled: true,
  ipExtractionConfig: null,
  // null = 跟随环境变量：本组用例的核心前置
  replayEnabled: null,
  replayCacheTtlMinutes: 30,
  cacheEffectivenessEnabled: null,
} satisfies Pick<
  SystemSettings,
  | "siteTitle"
  | "allowGlobalUsageView"
  | "currencyDisplay"
  | "billingModelSource"
  | "codexPriorityBillingSource"
  | "timezone"
  | "verboseProviderError"
  | "passThroughUpstreamErrorMessage"
  | "enableHttp2"
  | "enableHighConcurrencyMode"
  | "interceptAnthropicWarmupRequests"
  | "enableThinkingSignatureRectifier"
  | "enableThinkingBudgetRectifier"
  | "enableBillingHeaderRectifier"
  | "enableResponseInputRectifier"
  | "enableDeepSeekResponsesReasoningRectifier"
  | "enableCodexSessionIdCompletion"
  | "enableClaudeMetadataUserIdInjection"
  | "enableResponseFixer"
  | "allowNonConversationEndpointProviderFallback"
  | "fakeStreamingWhitelist"
  | "responseFixerConfig"
  | "quotaDbRefreshIntervalSeconds"
  | "quotaLeasePercent5h"
  | "quotaLeasePercentDaily"
  | "quotaLeasePercentWeekly"
  | "quotaLeasePercentMonthly"
  | "quotaLeaseCapUsd"
  | "ipGeoLookupEnabled"
  | "ipExtractionConfig"
  | "replayEnabled"
  | "replayCacheTtlMinutes"
  | "cacheEffectivenessEnabled"
>;

function loadMessages(locale: string) {
  const base = path.join(process.cwd(), `messages/${locale}/settings`);
  const read = (name: string) => JSON.parse(fs.readFileSync(path.join(base, name), "utf8"));

  return {
    settings: {
      common: read("common.json"),
      config: read("config.json"),
      requestFilters: read("requestFilters.json"),
    },
  };
}

function render(node: ReactNode) {
  const container = document.createElement("div");
  document.body.appendChild(container);
  const root = createRoot(container);

  act(() => {
    root.render(
      <NextIntlClientProvider locale="en" messages={loadMessages("en")} timeZone="UTC">
        {node}
      </NextIntlClientProvider>
    );
  });

  return {
    unmount: () => {
      act(() => root.unmount());
      container.remove();
    },
  };
}

async function submitForm() {
  const form = document.body.querySelector("form");
  if (!form) throw new Error("未找到系统设置表单");

  await act(async () => {
    form.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
    await Promise.resolve();
    await new Promise((resolve) => setTimeout(resolve, 0));
  });
}

describe("SystemSettingsForm replay/cache-effectiveness null 三态", () => {
  beforeEach(() => {
    document.body.innerHTML = "";
    vi.clearAllMocks();
  });

  test("未触碰开关时保存保持 null（跟随环境变量），不写死布尔覆写", async () => {
    const { unmount } = render(
      <SystemSettingsForm initialSettings={baseSettings} replayDefaultEnabled={true} />
    );

    expect(document.getElementById("replay-enabled")?.getAttribute("aria-checked")).toBe("true");

    await submitForm();

    expect(systemConfigActionMocks.saveSystemSettings).toHaveBeenCalledWith(
      expect.objectContaining({
        replayEnabled: null,
        cacheEffectivenessEnabled: null,
      })
    );

    unmount();
  });

  test("用户切换开关后保存为显式覆写，未动的另一开关仍为 null", async () => {
    const { unmount } = render(
      <SystemSettingsForm initialSettings={baseSettings} replayDefaultEnabled={true} />
    );

    const switchEl = document.getElementById("replay-enabled");
    if (!switchEl) throw new Error("未找到 replay-enabled 开关");
    await act(async () => {
      (switchEl as HTMLElement).click();
      await Promise.resolve();
    });

    await submitForm();

    expect(systemConfigActionMocks.saveSystemSettings).toHaveBeenCalledWith(
      expect.objectContaining({
        replayEnabled: false,
        cacheEffectivenessEnabled: null,
      })
    );

    unmount();
  });

  test("环境变量显式关闭时，null 覆写显示为关闭", () => {
    const { unmount } = render(
      <SystemSettingsForm initialSettings={baseSettings} replayDefaultEnabled={false} />
    );

    expect(document.getElementById("replay-enabled")?.getAttribute("aria-checked")).toBe("false");

    unmount();
  });

  test("显示默认 Replay 缓存时间并随系统设置提交", async () => {
    const { unmount } = render(
      <SystemSettingsForm initialSettings={baseSettings} replayDefaultEnabled={true} />
    );

    const ttlInput = document.getElementById("replay-cache-ttl-minutes") as HTMLInputElement | null;
    expect(ttlInput?.value).toBe("30");

    await act(async () => {
      if (!ttlInput) throw new Error("未找到 Replay 缓存时间输入框");
      const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")?.set;
      setter?.call(ttlInput, "45");
      ttlInput.dispatchEvent(new Event("input", { bubbles: true }));
      ttlInput.dispatchEvent(new Event("change", { bubbles: true }));
      await Promise.resolve();
    });
    await submitForm();

    expect(systemConfigActionMocks.saveSystemSettings).toHaveBeenCalledWith(
      expect.objectContaining({ replayCacheTtlMinutes: 45 })
    );

    unmount();
  });

  test("Replay 缓存时间错误码显示本地化消息", async () => {
    systemConfigActionMocks.saveSystemSettings.mockResolvedValueOnce({
      ok: false,
      error: "One or more fields are invalid.",
      errorCode: "REPLAY_CACHE_TTL_INVALID",
    });
    const { unmount } = render(
      <SystemSettingsForm initialSettings={baseSettings} replayDefaultEnabled={true} />
    );

    await submitForm();

    expect(sonnerMocks.toast.error).toHaveBeenCalledWith(
      loadMessages("en").settings.config.form.replayCacheTtlInvalid
    );

    unmount();
  });
});
