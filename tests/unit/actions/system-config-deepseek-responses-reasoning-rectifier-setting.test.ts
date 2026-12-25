import { describe, expect, test, vi } from "vitest";

vi.mock("server-only", () => ({}));

describe("enableDeepSeekResponsesReasoningRectifier system setting", () => {
  test("defaults to enabled in the DB-row transformer and keeps an explicit value", async () => {
    const { toSystemSettings } = await import("@/repository/_shared/transformers");

    expect(toSystemSettings(undefined).enableDeepSeekResponsesReasoningRectifier).toBe(true);
    expect(
      toSystemSettings({ id: 1, siteTitle: "CC Hub" }).enableDeepSeekResponsesReasoningRectifier
    ).toBe(true);
    expect(
      toSystemSettings({ id: 1, enableDeepSeekResponsesReasoningRectifier: false })
        .enableDeepSeekResponsesReasoningRectifier
    ).toBe(false);
  });

  test("is accepted by the settings update validation schema", async () => {
    const { UpdateSystemSettingsSchema } = await import("@/lib/validation/schemas");

    expect(
      UpdateSystemSettingsSchema.parse({ enableDeepSeekResponsesReasoningRectifier: false })
    ).toMatchObject({ enableDeepSeekResponsesReasoningRectifier: false });
    expect(
      UpdateSystemSettingsSchema.parse({}).enableDeepSeekResponsesReasoningRectifier
    ).toBeUndefined();
    expect(() =>
      UpdateSystemSettingsSchema.parse({ enableDeepSeekResponsesReasoningRectifier: "yes" })
    ).toThrow();
  });

  test("is exposed by the v1 system settings response and update schemas", async () => {
    const { SystemSettingsSchema, SystemSettingsUpdateSchema } = await import(
      "@/lib/api/v1/schemas/system-config"
    );

    expect(Object.keys(SystemSettingsSchema.shape)).toContain(
      "enableDeepSeekResponsesReasoningRectifier"
    );
    expect(
      SystemSettingsUpdateSchema.parse({ enableDeepSeekResponsesReasoningRectifier: false })
    ).toEqual({ enableDeepSeekResponsesReasoningRectifier: false });
  });

  test("defaults to enabled in the settings cache fallback", async () => {
    const { DEFAULT_SETTINGS } = await import("@/lib/config/system-settings-cache");

    expect(DEFAULT_SETTINGS.enableDeepSeekResponsesReasoningRectifier).toBe(true);
  });

  test("is stored as a non-null column that defaults to true", async () => {
    const { systemSettings } = await import("@/drizzle/schema");

    expect(systemSettings.enableDeepSeekResponsesReasoningRectifier.name).toBe(
      "enable_deepseek_responses_reasoning_rectifier"
    );
    expect(systemSettings.enableDeepSeekResponsesReasoningRectifier.notNull).toBe(true);
    expect(systemSettings.enableDeepSeekResponsesReasoningRectifier.default).toBe(true);
  });
});
