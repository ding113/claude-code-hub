import { describe, expect, test, vi } from "vitest";

function createThenableQuery<T>(result: T) {
  const query: any = Promise.resolve(result);

  query.from = vi.fn(() => query);
  query.orderBy = vi.fn(() => query);
  query.limit = vi.fn(() => query);

  query.set = vi.fn(() => query);
  query.where = vi.fn(() => query);
  query.returning = vi.fn(() => query);

  query.values = vi.fn(() => query);
  query.onConflictDoNothing = vi.fn(() => query);

  return query;
}

function createRejectedThenableQuery(error: unknown) {
  const query: any = {};

  query.from = vi.fn(() => query);
  query.orderBy = vi.fn(() => query);
  query.limit = vi.fn(() => Promise.reject(error));

  query.set = vi.fn(() => query);
  query.where = vi.fn(() => query);
  query.returning = vi.fn(() => Promise.reject(error));

  query.values = vi.fn(() => query);
  query.onConflictDoNothing = vi.fn(() => Promise.reject(error));

  return query;
}

describe("SystemSettings：数据库缺列时的保存兜底", () => {
  test("getSystemSettings 应稳定按最早记录读取，避免无序 LIMIT 1 丢失 IP 提取配置", async () => {
    vi.resetModules();

    const now = new Date("2026-04-24T00:00:00.000Z");
    vi.useFakeTimers();
    vi.setSystemTime(now);

    const selectQuery = createThenableQuery([
      {
        id: 1,
        siteTitle: "AutoBits CC Hub",
        allowGlobalUsageView: false,
        currencyDisplay: "USD",
        billingModelSource: "original",
        codexPriorityBillingSource: "requested",
        timezone: null,
        enableAutoCleanup: false,
        cleanupRetentionDays: 30,
        cleanupSchedule: "0 2 * * *",
        cleanupBatchSize: 10000,
        enableClientVersionCheck: false,
        verboseProviderError: false,
        passThroughUpstreamErrorMessage: true,
        enableHttp2: false,
        enableHighConcurrencyMode: false,
        interceptAnthropicWarmupRequests: false,
        enableThinkingSignatureRectifier: true,
        enableThinkingBudgetRectifier: true,
        enableBillingHeaderRectifier: true,
        enableResponseInputRectifier: true,
        allowNonConversationEndpointProviderFallback: true,
        enableCodexSessionIdCompletion: true,
        enableClaudeMetadataUserIdInjection: true,
        enableResponseFixer: true,
        responseFixerConfig: {
          fixTruncatedJson: true,
          fixSseFormat: true,
          fixEncoding: true,
          maxJsonDepth: 200,
          maxFixSize: 1024 * 1024,
        },
        quotaDbRefreshIntervalSeconds: 10,
        quotaLeasePercent5h: "0.05",
        quotaLeasePercentDaily: "0.05",
        quotaLeasePercentWeekly: "0.05",
        quotaLeasePercentMonthly: "0.05",
        quotaLeaseCapUsd: null,
        publicStatusWindowHours: 24,
        publicStatusAggregationIntervalMinutes: 5,
        ipExtractionConfig: {
          headers: [
            { name: "cf-connecting-ip" },
            { name: "x-real-ip" },
            { name: "x-forwarded-for", pick: "rightmost" },
          ],
        },
        ipGeoLookupEnabled: true,
        createdAt: now,
        updatedAt: now,
      },
    ]);
    const selectMock = vi.fn(() => selectQuery);

    vi.doMock("@/drizzle/db", () => ({
      db: {
        select: selectMock,
        update: vi.fn(() => createThenableQuery([])),
        insert: vi.fn(() => createThenableQuery([])),
        execute: vi.fn(async () => ({ count: 0 })),
      },
    }));

    const { getSystemSettings } = await import("@/repository/system-config");

    const result = await getSystemSettings();

    expect(selectQuery.orderBy).toHaveBeenCalledTimes(1);
    expect(result.ipExtractionConfig?.headers[0]?.name).toBe("cf-connecting-ip");

    vi.useRealTimers();
  });

  test("updateSystemSettings 遇到 42703（列缺失）应返回可行动的错误信息", async () => {
    vi.resetModules();

    const now = new Date("2026-01-04T00:00:00.000Z");
    vi.useFakeTimers();
    vi.setSystemTime(now);

    const selectQuery = createThenableQuery([
      {
        id: 1,
        siteTitle: "CC Hub",
        allowGlobalUsageView: false,
        currencyDisplay: "USD",
        billingModelSource: "original",
        enableAutoCleanup: false,
        cleanupRetentionDays: 30,
        cleanupSchedule: "0 2 * * *",
        cleanupBatchSize: 10000,
        enableClientVersionCheck: false,
        verboseProviderError: false,
        passThroughUpstreamErrorMessage: true,
        enableHttp2: false,
        interceptAnthropicWarmupRequests: false,
        createdAt: now,
        updatedAt: now,
      },
    ]);

    const selectMock = vi.fn(() => selectQuery);

    const updateQuery = createThenableQuery([] as unknown[]);
    updateQuery.returning = vi.fn(() => Promise.reject({ code: "42703" }));

    const updateMock = vi.fn(() => updateQuery);

    vi.doMock("@/drizzle/db", () => ({
      db: {
        select: selectMock,
        update: updateMock,
        insert: vi.fn(() => createThenableQuery([])),
        // 给 tests/setup.ts 的 afterAll 清理逻辑一个可用的 execute
        execute: vi.fn(async () => ({ count: 0 })),
      },
    }));

    const { updateSystemSettings } = await import("@/repository/system-config");

    await expect(updateSystemSettings({ siteTitle: "AutoBits CC Hub" })).rejects.toThrow(
      "system_settings 表列缺失"
    );

    vi.useRealTimers();
  });

  test("updateSystemSettings 遇到 42P01（表不存在）应提示先执行迁移", async () => {
    vi.resetModules();

    const now = new Date("2026-01-04T00:00:00.000Z");
    vi.useFakeTimers();
    vi.setSystemTime(now);

    const selectQuery = createThenableQuery([
      {
        id: 1,
        siteTitle: "CC Hub",
        allowGlobalUsageView: false,
        currencyDisplay: "USD",
        billingModelSource: "original",
        createdAt: now,
        updatedAt: now,
      },
    ]);
    const selectMock = vi.fn(() => selectQuery);

    const updateQuery = createThenableQuery([] as unknown[]);
    updateQuery.returning = vi.fn(() => Promise.reject({ code: "42P01" }));

    const updateMock = vi.fn(() => updateQuery);

    vi.doMock("@/drizzle/db", () => ({
      db: {
        select: selectMock,
        update: updateMock,
        insert: vi.fn(() => createThenableQuery([])),
        execute: vi.fn(async () => ({ count: 0 })),
      },
    }));

    const { updateSystemSettings } = await import("@/repository/system-config");

    await expect(updateSystemSettings({ siteTitle: "AutoBits CC Hub" })).rejects.toThrow(
      "系统设置数据表不存在"
    );

    vi.useRealTimers();
  });

  test("getSystemSettings 在仅缺 codex_priority_billing_source 列时应保留已有设置", async () => {
    vi.resetModules();

    const now = new Date("2026-01-04T00:00:00.000Z");
    vi.useFakeTimers();
    vi.setSystemTime(now);

    const selectMock = vi
      .fn()
      .mockReturnValueOnce(createRejectedThenableQuery({ code: "42703" }))
      .mockReturnValueOnce(
        createThenableQuery([
          {
            id: 1,
            siteTitle: "CC Hub",
            allowGlobalUsageView: false,
            currencyDisplay: "USD",
            billingModelSource: "original",
            timezone: "Asia/Shanghai",
            enableAutoCleanup: true,
            cleanupRetentionDays: 90,
            cleanupSchedule: "0 3 * * *",
            cleanupBatchSize: 5000,
            enableClientVersionCheck: true,
            verboseProviderError: true,
            passThroughUpstreamErrorMessage: true,
            enableHttp2: true,
            interceptAnthropicWarmupRequests: true,
            enableThinkingSignatureRectifier: false,
            enableThinkingBudgetRectifier: false,
            enableBillingHeaderRectifier: false,
            enableResponseInputRectifier: false,
            enableCodexSessionIdCompletion: false,
            enableClaudeMetadataUserIdInjection: false,
            enableResponseFixer: false,
            responseFixerConfig: {
              fixTruncatedJson: false,
              fixSseFormat: false,
              fixEncoding: false,
              maxJsonDepth: 50,
              maxFixSize: 2048,
            },
            quotaDbRefreshIntervalSeconds: 30,
            quotaLeasePercent5h: "0.10",
            quotaLeasePercentDaily: "0.11",
            quotaLeasePercentWeekly: "0.12",
            quotaLeasePercentMonthly: "0.13",
            quotaLeaseCapUsd: "1.50",
            createdAt: now,
            updatedAt: now,
          },
        ])
      );

    vi.doMock("@/drizzle/db", () => ({
      db: {
        select: selectMock,
        update: vi.fn(() => createThenableQuery([])),
        insert: vi.fn(() => createThenableQuery([])),
        execute: vi.fn(async () => ({ count: 0 })),
      },
    }));

    const { getSystemSettings } = await import("@/repository/system-config");

    const result = await getSystemSettings();

    expect(result.codexPriorityBillingSource).toBe("requested");
    expect(result.enableHttp2).toBe(true);
    expect(result.interceptAnthropicWarmupRequests).toBe(true);
    expect(result.verboseProviderError).toBe(true);
    expect(result.passThroughUpstreamErrorMessage).toBe(true);
    expect(result.quotaLeasePercentDaily).toBe(0.11);

    vi.useRealTimers();
  });

  test("getSystemSettings 在仅缺 cache_effectiveness_enabled 新列时应降级读取", async () => {
    vi.resetModules();

    const now = new Date("2026-01-04T00:00:00.000Z");
    vi.useFakeTimers();
    vi.setSystemTime(now);

    // 第一次 select(fullSelection) 因新列缺失而抛 42703；
    // The DeepSeek rectifier, memory admission and legacy hedge columns are the newest rungs,
    // so they are stripped before replay columns.
    const selectMock = vi
      .fn()
      .mockReturnValueOnce(createRejectedThenableQuery({ code: "42703" }))
      .mockReturnValueOnce(createRejectedThenableQuery({ code: "42703" }))
      .mockReturnValueOnce(createRejectedThenableQuery({ code: "42703" }))
      .mockReturnValueOnce(createRejectedThenableQuery({ code: "42703" }))
      .mockReturnValueOnce(createRejectedThenableQuery({ code: "42703" }))
      .mockReturnValueOnce(
        createThenableQuery([
          {
            id: 1,
            siteTitle: "CC Hub",
            allowGlobalUsageView: false,
            currencyDisplay: "USD",
            billingModelSource: "original",
            codexPriorityBillingSource: "requested",
            enableHttp2: true,
            enableThinkingSignatureRectifier: true,
            enableThinkingBudgetRectifier: true,
            createdAt: now,
            updatedAt: now,
          },
        ])
      );

    vi.doMock("@/drizzle/db", () => ({
      db: {
        select: selectMock,
        update: vi.fn(() => createThenableQuery([])),
        insert: vi.fn(() => createThenableQuery([])),
        execute: vi.fn(async () => ({ count: 0 })),
      },
    }));

    const { getSystemSettings } = await import("@/repository/system-config");

    const result = await getSystemSettings();

    // 降级读取成功（未抛错），缺失列由 transformer 落默认值。
    expect(selectMock).toHaveBeenCalledTimes(6);
    expect(result.siteTitle).toBe("CC Hub");
    expect(result.enableHttp2).toBe(true);
    expect(result.affinityIgnoreClientSessionId).toBe(true);
    expect(result.streamGateMode).toBe("enforce");
    expect(result.enableMemoryAdmission).toBe(false);
    expect(result.enableDeepSeekResponsesReasoningRectifier).toBe(true);

    const successfulSelection = selectMock.mock.calls[5]?.[0] as Record<string, unknown>;
    expect(successfulSelection).not.toHaveProperty("enableDeepSeekResponsesReasoningRectifier");
    expect(successfulSelection).not.toHaveProperty("enableMemoryAdmission");
    expect(successfulSelection).not.toHaveProperty("legacyHedgeMaxInFlight");
    expect(successfulSelection).not.toHaveProperty("replayCacheTtlMinutes");
    expect(successfulSelection).not.toHaveProperty("cacheEffectivenessEnabled");
    expect(successfulSelection).toHaveProperty("replayEnabled");
    expect(successfulSelection).toHaveProperty("affinityIgnoreClientSessionId");
    expect(successfulSelection).toHaveProperty("streamGateMode");
    expect(successfulSelection).toHaveProperty("stickyTimeoutCooldownMs");
    expect(successfulSelection).toHaveProperty("racingTotalTimeoutMs");
    expect(successfulSelection).toHaveProperty("enableGeminiFunctionIdRectifier");
    expect(successfulSelection).toHaveProperty("enableThinkingEffortConflictRectifier");

    vi.useRealTimers();
  });

  test("getSystemSettings 在缺少新列且无记录时应使用降级插入初始化", async () => {
    vi.resetModules();

    const now = new Date("2026-01-04T00:00:00.000Z");
    vi.useFakeTimers();
    vi.setSystemTime(now);

    const selectMock = vi
      .fn()
      .mockReturnValueOnce(createRejectedThenableQuery({ code: "42703" }))
      .mockReturnValueOnce(createThenableQuery([]))
      .mockReturnValueOnce(createRejectedThenableQuery({ code: "42703" }))
      .mockReturnValueOnce(
        createThenableQuery([
          {
            id: 1,
            siteTitle: "CC Hub",
            allowGlobalUsageView: false,
            currencyDisplay: "USD",
            billingModelSource: "original",
            createdAt: now,
            updatedAt: now,
          },
        ])
      );

    const rejectedInsertQuery = createThenableQuery([] as unknown[]);
    rejectedInsertQuery.onConflictDoNothing = vi.fn(() => Promise.reject({ code: "42703" }));

    const legacyInsertQuery = createThenableQuery([]);
    const insertMock = vi
      .fn()
      .mockReturnValueOnce(rejectedInsertQuery)
      .mockReturnValueOnce(legacyInsertQuery);

    vi.doMock("@/drizzle/db", () => ({
      db: {
        select: selectMock,
        update: vi.fn(() => createThenableQuery([])),
        insert: insertMock,
        execute: vi.fn(async () => ({ count: 0 })),
      },
    }));

    const { getSystemSettings } = await import("@/repository/system-config");

    const result = await getSystemSettings();

    expect(result.siteTitle).toBe("CC Hub");
    expect(result.codexPriorityBillingSource).toBe("requested");
    expect(insertMock).toHaveBeenCalledTimes(2);
    expect(legacyInsertQuery.values).toHaveBeenCalledWith(
      expect.objectContaining({
        siteTitle: "CC Hub",
        allowGlobalUsageView: false,
        currencyDisplay: "USD",
        billingModelSource: "original",
      })
    );
    expect(legacyInsertQuery.values).not.toHaveBeenCalledWith(
      expect.objectContaining({
        publicStatusWindowHours: expect.anything(),
      })
    );
    expect(legacyInsertQuery.values).not.toHaveBeenCalledWith(
      expect.objectContaining({
        publicStatusAggregationIntervalMinutes: expect.anything(),
      })
    );

    vi.useRealTimers();
  });

  test("updateSystemSettings 在仅缺新列时应降级保存其他字段", async () => {
    vi.resetModules();

    const now = new Date("2026-01-04T00:00:00.000Z");
    vi.useFakeTimers();
    vi.setSystemTime(now);

    const selectMock = vi
      .fn()
      .mockReturnValueOnce(createRejectedThenableQuery({ code: "42703" }))
      .mockReturnValueOnce(
        createThenableQuery([
          {
            id: 1,
            siteTitle: "CC Hub",
            allowGlobalUsageView: false,
            currencyDisplay: "USD",
            billingModelSource: "original",
            enableAutoCleanup: false,
            cleanupRetentionDays: 30,
            cleanupSchedule: "0 2 * * *",
            cleanupBatchSize: 10000,
            enableClientVersionCheck: false,
            verboseProviderError: false,
            enableHttp2: false,
            interceptAnthropicWarmupRequests: false,
            createdAt: now,
            updatedAt: now,
          },
        ])
      );

    const rejectedUpdateQuery = createThenableQuery([] as unknown[]);
    rejectedUpdateQuery.returning = vi.fn(() => Promise.reject({ code: "42703" }));

    const downgradedUpdateQuery = createThenableQuery([
      {
        id: 1,
        siteTitle: "Updated Title",
        allowGlobalUsageView: false,
        currencyDisplay: "USD",
        billingModelSource: "original",
        enableAutoCleanup: false,
        cleanupRetentionDays: 30,
        cleanupSchedule: "0 2 * * *",
        cleanupBatchSize: 10000,
        enableClientVersionCheck: false,
        verboseProviderError: false,
        enableHttp2: false,
        interceptAnthropicWarmupRequests: false,
        createdAt: now,
        updatedAt: now,
      },
    ]);

    const updateMock = vi
      .fn()
      .mockReturnValueOnce(rejectedUpdateQuery)
      .mockReturnValueOnce(downgradedUpdateQuery);

    vi.doMock("@/drizzle/db", () => ({
      db: {
        select: selectMock,
        update: updateMock,
        insert: vi.fn(() => createThenableQuery([])),
        execute: vi.fn(async () => ({ count: 0 })),
      },
    }));

    const { updateSystemSettings } = await import("@/repository/system-config");

    const result = await updateSystemSettings({
      siteTitle: "Updated Title",
      codexPriorityBillingSource: "actual",
      enableDeepSeekResponsesReasoningRectifier: true,
    });

    expect(result.siteTitle).toBe("Updated Title");
    expect(result.codexPriorityBillingSource).toBe("requested");
    expect(updateMock).toHaveBeenCalledTimes(2);

    vi.useRealTimers();
  });

  test("getSystemSettings 在仅缺 passThrough 新列时仍保留 highConcurrency 与 IP 相关既有配置", async () => {
    vi.resetModules();

    const now = new Date("2026-01-04T00:00:00.000Z");
    vi.useFakeTimers();
    vi.setSystemTime(now);

    const selectMock = vi
      .fn()
      .mockReturnValueOnce(createRejectedThenableQuery({ code: "42703" }))
      .mockReturnValueOnce(
        createThenableQuery([
          {
            id: 1,
            siteTitle: "CC Hub",
            allowGlobalUsageView: false,
            currencyDisplay: "USD",
            billingModelSource: "original",
            codexPriorityBillingSource: "requested",
            enableAutoCleanup: false,
            cleanupRetentionDays: 30,
            cleanupSchedule: "0 2 * * *",
            cleanupBatchSize: 10000,
            enableClientVersionCheck: false,
            verboseProviderError: false,
            enableHttp2: false,
            enableHighConcurrencyMode: true,
            interceptAnthropicWarmupRequests: false,
            ipExtractionConfig: {
              headers: [{ name: "cf-connecting-ip" }],
            },
            ipGeoLookupEnabled: false,
            createdAt: now,
            updatedAt: now,
          },
        ])
      );

    vi.doMock("@/drizzle/db", () => ({
      db: {
        select: selectMock,
        update: vi.fn(() => createThenableQuery([])),
        insert: vi.fn(() => createThenableQuery([])),
        execute: vi.fn(async () => ({ count: 0 })),
      },
    }));

    const { getSystemSettings } = await import("@/repository/system-config");

    const result = await getSystemSettings();

    expect(result.passThroughUpstreamErrorMessage).toBe(true);
    expect(result.enableHighConcurrencyMode).toBe(true);
    expect(result.ipGeoLookupEnabled).toBe(false);
    expect(result.ipExtractionConfig).toEqual({
      headers: [{ name: "cf-connecting-ip" }],
    });

    vi.useRealTimers();
  });

  test("updateSystemSettings 在仅缺 enable_high_concurrency_mode 列时，仍应保留 codexPriorityBillingSource 更新", async () => {
    vi.resetModules();

    const now = new Date("2026-01-04T00:00:00.000Z");
    vi.useFakeTimers();
    vi.setSystemTime(now);

    const selectMock = vi.fn().mockReturnValue(
      createThenableQuery([
        {
          id: 1,
          siteTitle: "CC Hub",
          allowGlobalUsageView: false,
          currencyDisplay: "USD",
          billingModelSource: "original",
          codexPriorityBillingSource: "requested",
          enableAutoCleanup: false,
          cleanupRetentionDays: 30,
          cleanupSchedule: "0 2 * * *",
          cleanupBatchSize: 10000,
          enableClientVersionCheck: false,
          verboseProviderError: false,
          enableHttp2: false,
          interceptAnthropicWarmupRequests: false,
          createdAt: now,
          updatedAt: now,
        },
      ])
    );

    const rejectedUpdateQuery = createThenableQuery([] as unknown[]);
    rejectedUpdateQuery.returning = vi.fn(() => Promise.reject({ code: "42703" }));

    const downgradedUpdateQuery = createThenableQuery([
      {
        id: 1,
        siteTitle: "Updated Title",
        allowGlobalUsageView: false,
        currencyDisplay: "USD",
        billingModelSource: "original",
        codexPriorityBillingSource: "actual",
        enableAutoCleanup: false,
        cleanupRetentionDays: 30,
        cleanupSchedule: "0 2 * * *",
        cleanupBatchSize: 10000,
        enableClientVersionCheck: false,
        verboseProviderError: false,
        enableHttp2: false,
        interceptAnthropicWarmupRequests: false,
        createdAt: now,
        updatedAt: now,
      },
    ]);

    const updateMock = vi
      .fn()
      .mockReturnValueOnce(rejectedUpdateQuery)
      .mockReturnValueOnce(downgradedUpdateQuery);

    vi.doMock("@/drizzle/db", () => ({
      db: {
        select: selectMock,
        update: updateMock,
        insert: vi.fn(() => createThenableQuery([])),
        execute: vi.fn(async () => ({ count: 0 })),
      },
    }));

    const { updateSystemSettings } = await import("@/repository/system-config");

    const result = await updateSystemSettings({
      siteTitle: "Updated Title",
      codexPriorityBillingSource: "actual",
      enableHighConcurrencyMode: true,
    });

    expect(result.siteTitle).toBe("Updated Title");
    expect(result.codexPriorityBillingSource).toBe("actual");
    expect(result.enableHighConcurrencyMode).toBe(false);
    expect(updateMock).toHaveBeenCalledTimes(2);

    vi.useRealTimers();
  });

  test("getSystemSettings 在仅缺 rectifier 与 passThrough 列时走 passThrough 世代并保留已有设置", async () => {
    vi.resetModules();

    const now = new Date("2026-01-04T00:00:00.000Z");
    vi.useFakeTimers();
    vi.setSystemTime(now);

    const selections: string[][] = [];
    const selectMock = vi.fn((selection: Record<string, unknown>) => {
      selections.push(Object.keys(selection));
      if (
        "enableDeepSeekResponsesReasoningRectifier" in selection ||
        "passThroughUpstreamErrorMessage" in selection
      ) {
        return createRejectedThenableQuery({ code: "42703" });
      }
      return createThenableQuery([
        {
          id: 1,
          siteTitle: "Era Hub",
          allowGlobalUsageView: false,
          currencyDisplay: "USD",
          billingModelSource: "original",
          enableHighConcurrencyMode: true,
          ipGeoLookupEnabled: false,
          createdAt: now,
          updatedAt: now,
        },
      ]);
    });

    vi.doMock("@/drizzle/db", () => ({
      db: {
        select: selectMock,
        update: vi.fn(() => createThenableQuery([])),
        insert: vi.fn(() => createThenableQuery([])),
        execute: vi.fn(async () => ({ count: 0 })),
      },
    }));

    const { getSystemSettings } = await import("@/repository/system-config");

    const result = await getSystemSettings();

    const successfulSelection = selections[selections.length - 1] ?? [];
    expect(successfulSelection).not.toContain("enableDeepSeekResponsesReasoningRectifier");
    expect(successfulSelection).not.toContain("passThroughUpstreamErrorMessage");
    expect(result.siteTitle).toBe("Era Hub");
    expect(result.enableHighConcurrencyMode).toBe(true);
    expect(result.enableDeepSeekResponsesReasoningRectifier).toBe(true);

    vi.useRealTimers();
  });

  test("updateSystemSettings 缺少 rectifier 列且显式关闭开关时应返回迁移错误并避免写入其他字段", async () => {
    vi.resetModules();

    const now = new Date("2026-01-04T00:00:00.000Z");
    vi.useFakeTimers();
    vi.setSystemTime(now);

    const selectMock = vi.fn(() =>
      createThenableQuery([
        {
          id: 1,
          siteTitle: "CC Hub",
          allowGlobalUsageView: false,
          currencyDisplay: "USD",
          billingModelSource: "original",
          createdAt: now,
          updatedAt: now,
        },
      ])
    );

    const rejectedUpdateQuery = createThenableQuery([] as unknown[]);
    rejectedUpdateQuery.returning = vi.fn(() => Promise.reject({ code: "42703" }));
    const downgradedUpdateQuery = createThenableQuery([
      {
        id: 1,
        siteTitle: "Updated Title",
        allowGlobalUsageView: false,
        currencyDisplay: "USD",
        billingModelSource: "original",
        createdAt: now,
        updatedAt: now,
      },
    ]);
    const updateMock = vi
      .fn()
      .mockReturnValueOnce(rejectedUpdateQuery)
      .mockReturnValueOnce(downgradedUpdateQuery);

    vi.doMock("@/drizzle/db", () => ({
      db: {
        select: selectMock,
        update: updateMock,
        insert: vi.fn(() => createThenableQuery([])),
        execute: vi.fn(async () => []),
      },
    }));

    const { updateSystemSettings } = await import("@/repository/system-config");

    await expect(
      updateSystemSettings({
        siteTitle: "Updated Title",
        enableDeepSeekResponsesReasoningRectifier: false,
      })
    ).rejects.toMatchObject({
      errorCode: "DEEPSEEK_RESPONSES_REASONING_RECTIFIER_MIGRATION_REQUIRED",
    });

    expect(updateMock).not.toHaveBeenCalled();

    vi.useRealTimers();
  });

  test("systemSettingsColumnExists 应按 search_path 解析的表关系查询 pg_attribute", async () => {
    vi.resetModules();

    const now = new Date("2026-01-04T00:00:00.000Z");
    vi.useFakeTimers();
    vi.setSystemTime(now);

    const selectMock = vi.fn(() =>
      createThenableQuery([
        {
          id: 1,
          siteTitle: "CC Hub",
          allowGlobalUsageView: false,
          currencyDisplay: "USD",
          billingModelSource: "original",
          createdAt: now,
          updatedAt: now,
        },
      ])
    );

    const executedSql: string[] = [];
    const executeMock = vi.fn(async (statement: unknown) => {
      const chunks = (statement as { queryChunks?: unknown[] })?.queryChunks ?? [];
      executedSql.push(
        chunks
          .map((chunk) => {
            const value = (chunk as { value?: unknown })?.value;
            return Array.isArray(value) ? value.join("") : String(chunk);
          })
          .join("")
      );
      return [];
    });

    vi.doMock("@/drizzle/db", () => ({
      db: {
        select: selectMock,
        update: vi.fn(),
        insert: vi.fn(() => createThenableQuery([])),
        execute: executeMock,
      },
    }));

    const { updateSystemSettings } = await import("@/repository/system-config");

    await expect(
      updateSystemSettings({ enableDeepSeekResponsesReasoningRectifier: false })
    ).rejects.toMatchObject({
      errorCode: "DEEPSEEK_RESPONSES_REASONING_RECTIFIER_MIGRATION_REQUIRED",
    });

    expect(executeMock).toHaveBeenCalledTimes(1);
    expect(executedSql[0]).toContain("pg_catalog.pg_attribute");
    expect(executedSql[0]).toContain("to_regclass('system_settings')");
    expect(executedSql[0]).not.toContain("current_schema()");

    vi.useRealTimers();
  });

  test("默认 db 路径在降级更新后触发 rectifier 迁移错误时应通过事务回滚其他字段", async () => {
    vi.resetModules();

    const now = new Date("2026-01-04T00:00:00.000Z");
    vi.useFakeTimers();
    vi.setSystemTime(now);

    const selectMock = vi.fn(() =>
      createThenableQuery([
        {
          id: 1,
          siteTitle: "CC Hub",
          allowGlobalUsageView: false,
          currencyDisplay: "USD",
          billingModelSource: "original",
          createdAt: now,
          updatedAt: now,
        },
      ])
    );

    let rolledBack = false;
    let committed = false;
    const txExecuteMock = vi.fn(async (statement: unknown) => {
      const chunks = (statement as { queryChunks?: unknown[] })?.queryChunks ?? [];
      const text = chunks
        .map((chunk) => {
          const value = (chunk as { value?: unknown })?.value;
          return Array.isArray(value) ? value.join("") : String(chunk);
        })
        .join("");
      if (text.includes("pg_catalog.pg_attribute")) {
        // 模拟 rectifier 列存在，但同批另一个较早的新列缺失导致降级重试剥离了 rectifier 列
        return [{ "?column?": 1 }];
      }
      return [];
    });

    const rejectedUpdateQuery = createThenableQuery([] as unknown[]);
    rejectedUpdateQuery.returning = vi.fn(() => Promise.reject({ code: "42703" }));
    const downgradedUpdateQuery = createThenableQuery([
      {
        id: 1,
        siteTitle: "Partial Title",
        allowGlobalUsageView: false,
        currencyDisplay: "USD",
        billingModelSource: "original",
        createdAt: now,
        updatedAt: now,
      },
    ]);
    const txUpdateMock = vi
      .fn()
      .mockReturnValueOnce(rejectedUpdateQuery)
      .mockReturnValueOnce(downgradedUpdateQuery);

    const transactionMock = vi.fn(async (fn: (tx: unknown) => Promise<unknown>) => {
      try {
        const result = await fn({ update: txUpdateMock, execute: txExecuteMock });
        committed = true;
        return result;
      } catch (error) {
        rolledBack = true;
        throw error;
      }
    });

    vi.doMock("@/drizzle/db", () => ({
      db: {
        select: selectMock,
        update: vi.fn(),
        insert: vi.fn(() => createThenableQuery([])),
        execute: vi.fn(async () => []),
        transaction: transactionMock,
      },
    }));

    const { updateSystemSettings } = await import("@/repository/system-config");

    await expect(
      updateSystemSettings({
        siteTitle: "Partial Title",
        enableDeepSeekResponsesReasoningRectifier: false,
      })
    ).rejects.toMatchObject({
      errorCode: "DEEPSEEK_RESPONSES_REASONING_RECTIFIER_MIGRATION_REQUIRED",
    });

    expect(transactionMock).toHaveBeenCalledTimes(1);
    expect(rolledBack).toBe(true);
    expect(committed).toBe(false);

    vi.useRealTimers();
  });
});
