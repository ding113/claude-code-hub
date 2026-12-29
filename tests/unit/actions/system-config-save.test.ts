import { beforeEach, describe, expect, it, vi } from "vitest";
import { locales } from "@/i18n/config";

// Mock dependencies
const getSessionMock = vi.fn();
const revalidatePathMock = vi.fn();
const invalidateSystemSettingsCacheMock = vi.fn();
const updateSystemSettingsMock = vi.fn();
const getSystemSettingsMock = vi.fn();
const publishCurrentPublicStatusConfigProjectionMock = vi.fn();
const schedulePublicStatusRebuildMock = vi.fn();

vi.mock("@/lib/auth", () => ({
  getSession: () => getSessionMock(),
}));

vi.mock("next/cache", () => ({
  revalidatePath: (...args: unknown[]) => revalidatePathMock(...args),
}));

vi.mock("@/lib/config", () => ({
  invalidateSystemSettingsCache: () => invalidateSystemSettingsCacheMock(),
}));

vi.mock("@/lib/logger", () => ({
  logger: {
    trace: vi.fn(),
    debug: vi.fn(),
    info: vi.fn(),
    warn: vi.fn(),
    error: vi.fn(),
  },
}));

vi.mock("@/lib/utils/timezone", () => ({
  resolveSystemTimezone: vi.fn(async () => "UTC"),
  isValidIANATimezone: vi.fn(() => true),
}));

vi.mock("@/repository/system-config", () => ({
  getSystemSettings: () => getSystemSettingsMock(),
  updateSystemSettings: (...args: unknown[]) => updateSystemSettingsMock(...args),
}));

vi.mock("@/lib/public-status/config-publisher", () => ({
  publishCurrentPublicStatusConfigProjection: (...args: unknown[]) =>
    publishCurrentPublicStatusConfigProjectionMock(...args),
}));

vi.mock("@/lib/public-status/rebuild-hints", () => ({
  schedulePublicStatusRebuild: (...args: unknown[]) => schedulePublicStatusRebuildMock(...args),
}));

// Import the action after mocks are set up
import { saveSystemSettings } from "@/actions/system-config";
import {
  DEEPSEEK_RESPONSES_REASONING_RECTIFIER_MIGRATION_REQUIRED_ERROR_CODE,
  DeepSeekResponsesReasoningRectifierMigrationRequiredError,
} from "@/lib/validation/deepseek-responses-reasoning-settings";

describe("saveSystemSettings", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    // Default: admin session
    getSessionMock.mockResolvedValue({ user: { id: 1, role: "admin" } });
    // Default: successful update
    updateSystemSettingsMock.mockResolvedValue({
      id: 1,
      siteTitle: "Test Site",
      allowGlobalUsageView: false,
      currencyDisplay: "CNY",
      billingModelSource: "original",
      codexPriorityBillingSource: "requested",
      timezone: null,
      enableAutoCleanup: false,
      cleanupRetentionDays: 30,
      cleanupSchedule: "0 3 * * *",
      cleanupBatchSize: 1000,
      enableClientVersionCheck: false,
      verboseProviderError: false,
      passThroughUpstreamErrorMessage: true,
      enableHttp2: false,
      enableHighConcurrencyMode: false,
      interceptAnthropicWarmupRequests: false,
      enableThinkingSignatureRectifier: false,
      enableThinkingBudgetRectifier: false,
      enableBillingHeaderRectifier: true,
      enableCodexSessionIdCompletion: false,
      enableClaudeMetadataUserIdInjection: false,
      enableResponseFixer: false,
      responseFixerConfig: {
        fixEncoding: false,
        fixStreamingJson: false,
        fixEmptyResponse: false,
        fixContentBlockDelta: false,
        maxRetries: 3,
        timeout: 5000,
      },
      quotaDbRefreshIntervalSeconds: 60,
      quotaLeasePercent5h: 0.05,
      quotaLeasePercentDaily: 0.05,
      quotaLeasePercentWeekly: 0.05,
      quotaLeasePercentMonthly: 0.05,
      quotaLeaseCapUsd: null,
      publicStatusWindowHours: 24,
      publicStatusAggregationIntervalMinutes: 5,
      createdAt: new Date(),
      updatedAt: new Date(),
    });
    publishCurrentPublicStatusConfigProjectionMock.mockResolvedValue({
      configVersion: "cfg-1",
      key: "public-status:v1:config:cfg-1",
      written: true,
      groupCount: 0,
    });
    schedulePublicStatusRebuildMock.mockResolvedValue({
      accepted: true,
      rebuildState: "rebuilding",
    });
  });

  it("should return error when user is not admin", async () => {
    getSessionMock.mockResolvedValue({ user: { id: 1, role: "user" } });

    const result = await saveSystemSettings({ siteTitle: "New Title" });

    expect(result.ok).toBe(false);
    expect(result.error).toContain("无权限");
    expect(updateSystemSettingsMock).not.toHaveBeenCalled();
  });

  it("should return error when user is not logged in", async () => {
    getSessionMock.mockResolvedValue(null);

    const result = await saveSystemSettings({ siteTitle: "New Title" });

    expect(result.ok).toBe(false);
    expect(result.error).toContain("无权限");
    expect(updateSystemSettingsMock).not.toHaveBeenCalled();
  });

  it("should call updateSystemSettings with validated data", async () => {
    const result = await saveSystemSettings({
      siteTitle: "New Site Title",
      verboseProviderError: true,
      passThroughUpstreamErrorMessage: false,
    });

    expect(result.ok).toBe(true);
    expect(updateSystemSettingsMock).toHaveBeenCalledWith(
      expect.objectContaining({
        siteTitle: "New Site Title",
        verboseProviderError: true,
        passThroughUpstreamErrorMessage: false,
      })
    );
  });

  it("accepts and forwards the Replay cache TTL", async () => {
    const result = await saveSystemSettings({ replayCacheTtlMinutes: 30 });

    expect(result.ok).toBe(true);
    expect(updateSystemSettingsMock).toHaveBeenCalledWith(
      expect.objectContaining({ replayCacheTtlMinutes: 30 })
    );
  });

  it.each([5, 120])("accepts Replay cache TTL boundary %s", async (value) => {
    const result = await saveSystemSettings({ replayCacheTtlMinutes: value });

    expect(result.ok).toBe(true);
    expect(updateSystemSettingsMock).toHaveBeenCalledWith(
      expect.objectContaining({ replayCacheTtlMinutes: value })
    );
  });

  it.each([4, 121, 30.5])("rejects invalid Replay cache TTL %s", async (value) => {
    const result = await saveSystemSettings({ replayCacheTtlMinutes: value });

    expect(result).toMatchObject({
      ok: false,
      error: "Replay cache TTL validation failed.",
      errorCode: "REPLAY_CACHE_TTL_INVALID",
    });
    expect(updateSystemSettingsMock).not.toHaveBeenCalled();
  });

  it("returns a structured error code for invalid Discovery field ranges", async () => {
    const result = await saveSystemSettings({ discoveryConcurrency: 33 });

    expect(result).toMatchObject({
      ok: false,
      error: "Discovery settings validation failed.",
      errorCode: "DISCOVERY_SETTINGS_INVALID",
    });
    expect(updateSystemSettingsMock).not.toHaveBeenCalled();
  });

  it("preserves the structured Discovery window error code from schema validation", async () => {
    const result = await saveSystemSettings({
      discoverySlaMs: 10_000,
      stickySlaMs: 20_000,
      maxDiscoveryRounds: 2,
      racingTotalTimeoutMs: 30_000,
    });

    expect(result).toMatchObject({
      ok: false,
      error: "Discovery settings validation failed.",
      errorCode: "DISCOVERY_WINDOW_INVALID",
    });
    expect(updateSystemSettingsMock).not.toHaveBeenCalled();
  });

  it("should invalidate system settings cache after successful save", async () => {
    await saveSystemSettings({ siteTitle: "New Title" });

    expect(invalidateSystemSettingsCacheMock).toHaveBeenCalled();
  });

  it("should republish the public-status projection and queue a rebuild for relevant config changes", async () => {
    await saveSystemSettings({
      siteTitle: "New Title",
      timezone: "UTC",
    });

    expect(publishCurrentPublicStatusConfigProjectionMock).toHaveBeenCalledWith({
      reason: "save-system-settings",
    });
    expect(schedulePublicStatusRebuildMock).toHaveBeenCalledWith({
      intervalMinutes: 5,
      rangeHours: 24,
      reason: "system-settings-updated",
    });
  });

  it("should skip public-status projection updates for unrelated system settings", async () => {
    await saveSystemSettings({ verboseProviderError: true });

    expect(publishCurrentPublicStatusConfigProjectionMock).not.toHaveBeenCalled();
    expect(schedulePublicStatusRebuildMock).not.toHaveBeenCalled();
  });

  it("should preserve omission of passThroughUpstreamErrorMessage on partial updates", async () => {
    await saveSystemSettings({ siteTitle: "No Toggle Change" });

    expect(updateSystemSettingsMock).toHaveBeenCalledWith(
      expect.not.objectContaining({
        passThroughUpstreamErrorMessage: false,
      })
    );
  });

  it("should surface a warning when the public-status projection publish fails", async () => {
    publishCurrentPublicStatusConfigProjectionMock.mockResolvedValueOnce({
      configVersion: "cfg-2",
      key: "public-status:v1:config:cfg-2",
      written: false,
      groupCount: 0,
    });

    const result = await saveSystemSettings({ siteTitle: "New Title" });

    expect(result).toMatchObject({
      ok: true,
      data: {
        publicStatusProjectionWarningCode: "PUBLIC_STATUS_PROJECTION_PUBLISH_FAILED",
      },
    });
    expect(schedulePublicStatusRebuildMock).not.toHaveBeenCalled();
  });

  it("should surface a warning when rebuild hint scheduling fails", async () => {
    schedulePublicStatusRebuildMock.mockRejectedValueOnce(new Error("redis unavailable"));

    const result = await saveSystemSettings({ siteTitle: "New Title" });

    expect(result).toMatchObject({
      ok: true,
      data: {
        publicStatusProjectionWarningCode: "PUBLIC_STATUS_BACKGROUND_REFRESH_PENDING",
      },
    });
  });

  describe("revalidatePath locale coverage", () => {
    it("should revalidate paths for ALL supported locales", async () => {
      await saveSystemSettings({ siteTitle: "New Title" });

      // Collect all revalidatePath calls
      const calls = revalidatePathMock.mock.calls.map((call) => call[0]);

      // Check that each locale's settings/config path is revalidated
      for (const locale of locales) {
        const expectedSettingsPath = `/${locale}/settings/config`;
        expect(calls).toContain(expectedSettingsPath);
      }
    });

    it("should revalidate dashboard paths for ALL supported locales", async () => {
      await saveSystemSettings({ siteTitle: "New Title" });

      const calls = revalidatePathMock.mock.calls.map((call) => call[0]);

      // Check that each locale's dashboard path is revalidated
      for (const locale of locales) {
        const expectedDashboardPath = `/${locale}/dashboard`;
        expect(calls).toContain(expectedDashboardPath);
      }
    });

    it("should revalidate root layout", async () => {
      await saveSystemSettings({ siteTitle: "New Title" });

      // Check that root layout is revalidated
      expect(revalidatePathMock).toHaveBeenCalledWith("/", "layout");
    });

    it("should call revalidatePath at least 2 * locales.length + 1 times", async () => {
      await saveSystemSettings({ siteTitle: "New Title" });

      // 2 paths per locale (settings/config + dashboard) + 1 for root layout
      const expectedMinCalls = locales.length * 2 + 1;
      expect(revalidatePathMock).toHaveBeenCalledTimes(expectedMinCalls);
    });
  });

  it("should return updated settings on success", async () => {
    const mockUpdated = {
      id: 1,
      siteTitle: "Updated Title",
      allowGlobalUsageView: true,
      currencyDisplay: "USD",
      billingModelSource: "original",
      codexPriorityBillingSource: "actual",
      timezone: "America/New_York",
      enableAutoCleanup: false,
      cleanupRetentionDays: 30,
      cleanupSchedule: "0 3 * * *",
      cleanupBatchSize: 1000,
      enableClientVersionCheck: false,
      verboseProviderError: true,
      passThroughUpstreamErrorMessage: false,
      enableHttp2: true,
      enableHighConcurrencyMode: true,
      interceptAnthropicWarmupRequests: false,
      enableThinkingSignatureRectifier: false,
      enableThinkingBudgetRectifier: false,
      enableBillingHeaderRectifier: true,
      enableCodexSessionIdCompletion: false,
      enableClaudeMetadataUserIdInjection: false,
      enableResponseFixer: false,
      responseFixerConfig: {
        fixEncoding: false,
        fixStreamingJson: false,
        fixEmptyResponse: false,
        fixContentBlockDelta: false,
        maxRetries: 3,
        timeout: 5000,
      },
      quotaDbRefreshIntervalSeconds: 60,
      quotaLeasePercent5h: 0.05,
      quotaLeasePercentDaily: 0.05,
      quotaLeasePercentWeekly: 0.05,
      quotaLeasePercentMonthly: 0.05,
      quotaLeaseCapUsd: null,
      publicStatusWindowHours: 24,
      publicStatusAggregationIntervalMinutes: 5,
      createdAt: new Date(),
      updatedAt: new Date(),
    };
    updateSystemSettingsMock.mockResolvedValue(mockUpdated);

    const result = await saveSystemSettings({
      siteTitle: "Updated Title",
      allowGlobalUsageView: true,
      currencyDisplay: "USD",
      codexPriorityBillingSource: "actual",
      timezone: "America/New_York",
      verboseProviderError: true,
      passThroughUpstreamErrorMessage: false,
      enableHttp2: true,
      enableHighConcurrencyMode: true,
    });

    expect(result.ok).toBe(true);
    expect(result.data).toEqual({
      ...mockUpdated,
      publicStatusProjectionWarningCode: null,
    });
  });

  it("should handle repository errors gracefully", async () => {
    updateSystemSettingsMock.mockRejectedValue(new Error("Database error"));

    const result = await saveSystemSettings({ siteTitle: "New Title" });

    expect(result.ok).toBe(false);
    expect(result.error).toContain("Database error");
  });

  it("should pass codexPriorityBillingSource through validation and save", async () => {
    const result = await saveSystemSettings({
      codexPriorityBillingSource: "actual",
    });

    expect(result.ok).toBe(true);
    expect(updateSystemSettingsMock).toHaveBeenCalledWith(
      expect.objectContaining({
        codexPriorityBillingSource: "actual",
      })
    );
  });

  it("should pass enableHighConcurrencyMode through validation and save", async () => {
    const result = await saveSystemSettings({
      enableHighConcurrencyMode: true,
    });

    expect(result.ok).toBe(true);
    expect(updateSystemSettingsMock).toHaveBeenCalledWith(
      expect.objectContaining({
        enableHighConcurrencyMode: true,
      })
    );
  });

  it("should return a stable migration error code for the DeepSeek rectifier setting", async () => {
    updateSystemSettingsMock.mockRejectedValue(
      new DeepSeekResponsesReasoningRectifierMigrationRequiredError()
    );

    const result = await saveSystemSettings({
      enableDeepSeekResponsesReasoningRectifier: false,
    });

    expect(result).toMatchObject({
      ok: false,
      errorCode: DEEPSEEK_RESPONSES_REASONING_RECTIFIER_MIGRATION_REQUIRED_ERROR_CODE,
    });
  });

  it("校验并保存内存准入和压缩探测设置后使缓存失效", async () => {
    const result = await saveSystemSettings({
      enableMemoryAdmission: true,
      enableCompressionProbe: true,
    });

    expect(result.ok).toBe(true);
    expect(updateSystemSettingsMock).toHaveBeenCalledWith(
      expect.objectContaining({
        enableMemoryAdmission: true,
        enableCompressionProbe: true,
      })
    );
    expect(invalidateSystemSettingsCacheMock).toHaveBeenCalledTimes(1);
  });
});
