import { z } from "zod";
import {
  CODEX_IMAGE_GENERATION_PREFERENCE_VALUES,
  CODEX_REASONING_EFFORT_PREFERENCE_VALUES,
  NEW_API_ACCESS_TOKEN_MAX_LENGTH,
  NEW_API_USER_ID_MAX,
  PROVIDER_DEFAULTS,
  PROVIDER_KEY_MAX_LENGTH,
  PROVIDER_LIMITS,
  PROVIDER_TIMEOUT_LIMITS,
} from "@/lib/constants/provider.constants";
import { USER_LIMITS } from "@/lib/constants/user.constants";
import { normalizeCustomHeadersRecord } from "@/lib/custom-headers";
import { PROVIDER_ALLOWED_MODEL_RULES_SCHEMA } from "@/lib/provider-allowed-model-schema";
import { PROVIDER_MODEL_REDIRECT_RULES_SCHEMA } from "@/lib/provider-model-redirect-schema";
import {
  MAX_PUBLIC_STATUS_RANGE_HOURS,
  PUBLIC_STATUS_INTERVAL_OPTIONS,
} from "@/lib/public-status/constants";
import { CURRENCY_CONFIG } from "@/lib/utils/currency";
import { isValidIANATimezone } from "@/lib/utils/timezone-shared";
import {
  DISCOVERY_FIELD_LIMITS,
  DISCOVERY_SETTINGS_INVALID_ERROR_CODE,
  DISCOVERY_WINDOW_INVALID_ERROR_CODE,
} from "@/lib/validation/discovery-settings";
import {
  REPLAY_CACHE_TTL_INVALID_ERROR_CODE,
  REPLAY_CACHE_TTL_MINUTES_MAX,
  REPLAY_CACHE_TTL_MINUTES_MIN,
} from "@/lib/validation/replay-settings";

export {
  DISCOVERY_SETTINGS_INVALID_ERROR_CODE,
  DISCOVERY_WINDOW_INVALID_ERROR_CODE,
} from "@/lib/validation/discovery-settings";

export const LEGACY_HEDGE_MAX_IN_FLIGHT_INVALID_ERROR_CODE = "LEGACY_HEDGE_MAX_IN_FLIGHT_INVALID";

export function getLegacyHedgeMaxInFlightValidationErrorCode(
  issues: ReadonlyArray<{ message: string; path: readonly PropertyKey[] }>
): string | undefined {
  return issues.some(
    (issue) =>
      issue.path[0] === "legacyHedgeMaxInFlight" ||
      issue.message === LEGACY_HEDGE_MAX_IN_FLIGHT_INVALID_ERROR_CODE
  )
    ? LEGACY_HEDGE_MAX_IN_FLIGHT_INVALID_ERROR_CODE
    : undefined;
}

const CACHE_TTL_PREFERENCE = z.enum(["inherit", "5m", "1h"]);
const CONTEXT_1M_PREFERENCE = z.enum(["inherit", "force_enable", "disabled"]);

// Codex（Responses API）供应商级覆写偏好
const CODEX_REASONING_EFFORT_PREFERENCE = z.enum(CODEX_REASONING_EFFORT_PREFERENCE_VALUES);
const CODEX_REASONING_SUMMARY_PREFERENCE = z.enum(["inherit", "auto", "detailed"]);
const CODEX_TEXT_VERBOSITY_PREFERENCE = z.enum(["inherit", "low", "medium", "high"]);
const CODEX_PARALLEL_TOOL_CALLS_PREFERENCE = z.enum(["inherit", "true", "false"]);
const CODEX_IMAGE_GENERATION_PREFERENCE = z.enum(CODEX_IMAGE_GENERATION_PREFERENCE_VALUES);
const CODEX_SERVICE_TIER_PREFERENCE = z.enum(["inherit", "auto", "default", "flex", "priority"]);

// Anthropic preference schemas for max_tokens and thinking.budget_tokens
// Values stored as JSON string: "inherit" or numeric string like "32000"
const ANTHROPIC_MAX_TOKENS_PREFERENCE = z.union([
  z.literal("inherit"),
  z
    .string()
    .regex(/^\d+$/, 'max_tokens 必须为 "inherit" 或数字字符串')
    .refine(
      (val) => {
        const num = Number.parseInt(val, 10);
        return num >= 1 && num <= 64000;
      },
      { message: "max_tokens 必须在 1 到 64000 之间" }
    ),
]);

const ANTHROPIC_THINKING_BUDGET_PREFERENCE = z.union([
  z.literal("inherit"),
  z
    .string()
    .regex(/^\d+$/, 'thinking.budget_tokens 必须为 "inherit" 或数字字符串')
    .refine(
      (val) => {
        const num = Number.parseInt(val, 10);
        return num >= 1024 && num <= 32000;
      },
      { message: "thinking.budget_tokens 必须在 1024 到 32000 之间" }
    ),
]);

const ANTHROPIC_ADAPTIVE_THINKING_CONFIG = z
  .object({
    effort: z.enum(["low", "medium", "high", "xhigh", "max"]),
    modelMatchMode: z.enum(["specific", "all"]),
    models: z.array(z.string().min(1).max(100)).max(50),
  })
  .refine((data) => data.modelMatchMode !== "specific" || data.models.length > 0, {
    message: "models must not be empty when modelMatchMode is 'specific'",
    path: ["models"],
  })
  .nullable()
  .optional();

// Gemini (generateContent API) Google Search preference
// - 'inherit': follow client request (default)
// - 'enabled': force inject googleSearch tool
// - 'disabled': force remove googleSearch tool from request
const GEMINI_GOOGLE_SEARCH_PREFERENCE = z.enum(["inherit", "enabled", "disabled"]);
const XFF_PICK_SCHEMA = z.union([
  z.literal("leftmost"),
  z.literal("rightmost"),
  z.object({
    kind: z.literal("index"),
    index: z.number().int().min(0),
  }),
]);

const optionalPreprocessed = <T extends z.ZodType>(
  preprocess: (value: unknown) => unknown,
  schema: T
) => z.preprocess(preprocess, schema.optional()).optional();

const CLIENT_PATTERN_SCHEMA = z
  .string()
  .trim()
  .min(1, "客户端模式不能为空")
  .max(64, "客户端模式长度不能超过64个字符");
const CLIENT_PATTERN_ARRAY_SCHEMA = z
  .array(CLIENT_PATTERN_SCHEMA)
  .max(50, "客户端模式数量不能超过50个");
const OPTIONAL_CLIENT_PATTERN_ARRAY_SCHEMA = optionalPreprocessed(
  (value) => (value === null ? [] : value),
  CLIENT_PATTERN_ARRAY_SCHEMA
);
const OPTIONAL_CLIENT_PATTERN_ARRAY_WITH_DEFAULT_SCHEMA =
  OPTIONAL_CLIENT_PATTERN_ARRAY_SCHEMA.default([]);

/**
 * 用户创建数据验证schema
 */
export const CreateUserSchema = z.object({
  name: z.string().min(1, "用户名不能为空").max(64, "用户名不能超过64个字符"),
  note: z.string().max(200, "备注不能超过200个字符").optional().default(""),
  providerGroup: z
    .string()
    .max(200, "供应商分组不能超过200个字符")
    .nullable()
    .optional()
    .default(""),
  tags: z
    .array(z.string().max(32, "标签长度不能超过32个字符"))
    .max(20, "标签数量不能超过20个")
    .optional()
    .default([]),
  rpm: z.coerce
    .number()
    .int("RPM必须是整数")
    .min(USER_LIMITS.RPM.MIN, `RPM不能低于${USER_LIMITS.RPM.MIN}`)
    .max(USER_LIMITS.RPM.MAX, `RPM不能超过${USER_LIMITS.RPM.MAX}`)
    .nullable()
    .optional(),
  dailyQuota: z.coerce
    .number()
    .min(USER_LIMITS.DAILY_QUOTA.MIN, `每日额度不能低于${USER_LIMITS.DAILY_QUOTA.MIN}美元`)
    .max(USER_LIMITS.DAILY_QUOTA.MAX, `每日额度不能超过${USER_LIMITS.DAILY_QUOTA.MAX}美元`)
    .nullable()
    .optional(),
  limit5hUsd: z.coerce
    .number()
    .min(0, "5小时消费上限不能为负数")
    .max(10000, "5小时消费上限不能超过10000美元")
    .nullable()
    .optional(),
  limit5hResetMode: z.enum(["fixed", "rolling"]).optional().default("rolling"),
  limitWeeklyUsd: z.coerce
    .number()
    .min(0, "周消费上限不能为负数")
    .max(50000, "周消费上限不能超过50000美元")
    .nullable()
    .optional(),
  limitMonthlyUsd: z.coerce
    .number()
    .min(0, "月消费上限不能为负数")
    .max(200000, "月消费上限不能超过200000美元")
    .nullable()
    .optional(),
  limitTotalUsd: z.coerce
    .number()
    .min(0, "总消费上限不能为负数")
    .max(10000000, "总消费上限不能超过10000000美元")
    .nullable()
    .optional(),
  limitConcurrentSessions: z.coerce
    .number()
    .int("并发Session上限必须是整数")
    .min(0, "并发Session上限不能为负数")
    .max(1000, "并发Session上限不能超过1000")
    .nullable()
    .optional(),
  // User status and expiry management
  isEnabled: z.boolean().optional().default(true),
  expiresAt: optionalPreprocessed(
    (val) => {
      // null/undefined/空字符串 -> 视为未设置
      if (val === null || val === undefined || val === "") return undefined;

      // 已经是 Date 对象
      if (val instanceof Date) {
        // 验证是否为有效日期，无效则返回原值让后续报错
        if (Number.isNaN(val.getTime())) return val;
        return val;
      }

      // 字符串日期 -> 转换为 Date 对象
      if (typeof val === "string") {
        const date = new Date(val);
        // 验证是否为有效日期，无效则返回原值让后续报错
        if (Number.isNaN(date.getTime())) return val;
        return date;
      }

      // 其他类型返回原值，让 z.date() 报错
      return val;
    },
    z.date().superRefine((date, ctx) => {
      const now = new Date();

      // 检查是否为将来时间
      if (date <= now) {
        ctx.addIssue({
          code: z.ZodIssueCode.custom,
          message: "过期时间必须是将来时间",
        });
      }

      // 限制最大续期时长(10年)
      const maxExpiry = new Date(now.getTime());
      maxExpiry.setFullYear(maxExpiry.getFullYear() + 10);
      if (date > maxExpiry) {
        ctx.addIssue({
          code: z.ZodIssueCode.custom,
          message: "过期时间不能超过10年",
        });
      }
    })
  ),
  // Daily quota reset mode
  dailyResetMode: z.enum(["fixed", "rolling"]).optional().default("fixed"),
  dailyResetTime: z
    .string()
    .regex(/^([01]\d|2[0-3]):[0-5]\d$/, "重置时间格式必须为 HH:mm")
    .optional()
    .default("00:00"),
  // Allowed clients (CLI/IDE restrictions)
  allowedClients: OPTIONAL_CLIENT_PATTERN_ARRAY_WITH_DEFAULT_SCHEMA,
  // Blocked clients (CLI/IDE restrictions)
  blockedClients: OPTIONAL_CLIENT_PATTERN_ARRAY_WITH_DEFAULT_SCHEMA,
  // Allowed models (AI model restrictions)
  allowedModels: z
    .array(z.string().max(64, "模型名称长度不能超过64个字符"))
    .max(50, "模型数量不能超过50个")
    .optional()
    .default([]),
});

/**
 * 用户更新数据验证schema
 */
export const UpdateUserSchema = z.object({
  name: z.string().min(1, "用户名不能为空").max(64, "用户名不能超过64个字符").optional(),
  note: z.string().max(200, "备注不能超过200个字符").optional(),
  providerGroup: z.string().max(200, "供应商分组不能超过200个字符").nullable().optional(),
  tags: z
    .array(z.string().max(32, "标签长度不能超过32个字符"))
    .max(20, "标签数量不能超过20个")
    .optional(),
  rpm: z.coerce
    .number()
    .int("RPM必须是整数")
    .min(USER_LIMITS.RPM.MIN, `RPM不能低于${USER_LIMITS.RPM.MIN}`)
    .max(USER_LIMITS.RPM.MAX, `RPM不能超过${USER_LIMITS.RPM.MAX}`)
    .optional(),
  dailyQuota: z.coerce
    .number()
    .min(USER_LIMITS.DAILY_QUOTA.MIN, `每日额度不能低于${USER_LIMITS.DAILY_QUOTA.MIN}美元`)
    .max(USER_LIMITS.DAILY_QUOTA.MAX, `每日额度不能超过${USER_LIMITS.DAILY_QUOTA.MAX}美元`)
    .nullable()
    .optional(),
  limit5hUsd: z.coerce
    .number()
    .min(0, "5小时消费上限不能为负数")
    .max(10000, "5小时消费上限不能超过10000美元")
    .nullable()
    .optional(),
  limit5hResetMode: z.enum(["fixed", "rolling"]).optional(),
  limitWeeklyUsd: z.coerce
    .number()
    .min(0, "周消费上限不能为负数")
    .max(50000, "周消费上限不能超过50000美元")
    .nullable()
    .optional(),
  limitMonthlyUsd: z.coerce
    .number()
    .min(0, "月消费上限不能为负数")
    .max(200000, "月消费上限不能超过200000美元")
    .nullable()
    .optional(),
  limitTotalUsd: z.coerce
    .number()
    .min(0, "总消费上限不能为负数")
    .max(10000000, "总消费上限不能超过10000000美元")
    .nullable()
    .optional(),
  limitConcurrentSessions: z.coerce
    .number()
    .int("并发Session上限必须是整数")
    .min(0, "并发Session上限不能为负数")
    .max(1000, "并发Session上限不能超过1000")
    .nullable()
    .optional(),
  // User status and expiry management
  isEnabled: z.boolean().optional(),
  expiresAt: optionalPreprocessed(
    (val) => {
      // 更新语义：
      // - undefined：不更新该字段
      // - null/空字符串：显式清除过期时间（永不过期）
      if (val === undefined) return undefined;
      if (val === null || val === "") return null;

      // 已经是 Date 对象
      if (val instanceof Date) {
        // 验证是否为有效日期，无效则返回原值让后续报错
        if (Number.isNaN(val.getTime())) return val;
        return val;
      }

      // 字符串日期 -> 转换为 Date 对象
      if (typeof val === "string") {
        const date = new Date(val);
        // 验证是否为有效日期，无效则返回原值让后续报错
        if (Number.isNaN(date.getTime())) return val;
        return date;
      }

      // 其他类型返回原值，让 z.date() 报错
      return val;
    },
    z
      .date()
      .nullable()
      .superRefine((date, ctx) => {
        if (!date) {
          return; // 允许空值
        }

        // 更新时不限制过去时间（允许立即让用户过期）

        // 限制最大续期时长(10年)
        const now = new Date();
        const maxExpiry = new Date(now.getTime());
        maxExpiry.setFullYear(maxExpiry.getFullYear() + 10);
        if (date > maxExpiry) {
          ctx.addIssue({
            code: z.ZodIssueCode.custom,
            message: "过期时间不能超过10年",
          });
        }
      })
  ),
  // Daily quota reset mode
  dailyResetMode: z.enum(["fixed", "rolling"]).optional(),
  dailyResetTime: z
    .string()
    .regex(/^([01]\d|2[0-3]):[0-5]\d$/, "重置时间格式必须为 HH:mm")
    .optional(),
  // Allowed clients (CLI/IDE restrictions)
  allowedClients: OPTIONAL_CLIENT_PATTERN_ARRAY_SCHEMA,
  // Blocked clients (CLI/IDE restrictions)
  blockedClients: OPTIONAL_CLIENT_PATTERN_ARRAY_SCHEMA,
  // Allowed models (AI model restrictions)
  allowedModels: z
    .array(z.string().max(64, "模型名称长度不能超过64个字符"))
    .max(50, "模型数量不能超过50个")
    .optional(),
});

/**
 * 密钥表单数据验证schema
 */
export const KeyFormSchema = z.object({
  name: z.string().min(1, "密钥名称不能为空").max(64, "密钥名称不能超过64个字符"),
  expiresAt: z
    .string()
    .optional()
    .default("")
    .transform((val) => (val === "" ? undefined : val)),
  // Web UI 登录权限控制
  canLoginWebUi: z.boolean().optional().default(true),
  // 金额限流配置
  limit5hUsd: z.coerce
    .number()
    .min(0, "5小时消费上限不能为负数")
    .max(10000, "5小时消费上限不能超过10000美元")
    .nullable()
    .optional(),
  limit5hResetMode: z.enum(["fixed", "rolling"]).optional().default("rolling"),
  limitDailyUsd: z.coerce
    .number()
    .min(0, "每日消费上限不能为负数")
    .max(10000, "每日消费上限不能超过10000美元")
    .nullable()
    .optional(),
  dailyResetMode: z.enum(["fixed", "rolling"]).optional().default("fixed"),
  dailyResetTime: z
    .string()
    .regex(/^([01]?[0-9]|2[0-3]):[0-5][0-9]$/, "重置时间格式必须为 HH:mm")
    .optional()
    .default("00:00"),
  limitWeeklyUsd: z.coerce
    .number()
    .min(0, "周消费上限不能为负数")
    .max(50000, "周消费上限不能超过50000美元")
    .nullable()
    .optional(),
  limitMonthlyUsd: z.coerce
    .number()
    .min(0, "月消费上限不能为负数")
    .max(200000, "月消费上限不能超过200000美元")
    .nullable()
    .optional(),
  limitTotalUsd: z.coerce
    .number()
    .min(0, "总消费上限不能为负数")
    .max(10000000, "总消费上限不能超过10000000美元")
    .nullable()
    .optional(),
  limitConcurrentSessions: z.coerce
    .number()
    .int("并发Session上限必须是整数")
    .min(0, "并发Session上限不能为负数")
    .max(1000, "并发Session上限不能超过1000")
    .optional()
    .default(0),
  providerGroup: z
    .string()
    .max(200, "供应商分组不能超过200个字符")
    .nullable()
    .optional()
    .default(""),
  cacheTtlPreference: CACHE_TTL_PREFERENCE.optional().default("inherit"),
});

// 共享：自定义请求头的 zod 校验器，复用 normalizeCustomHeadersRecord 中的全部规则（含动态模板）。
// 行为：
// - 缺失 → 输出中省略字段（保留可选性，不修改既有行为）
// - 显式 null → null（清空）
// - {} → null（归一化为清空）
// - 合法对象 → 通过
// - 否则触发自定义 zod issue，错误码以 custom_headers_<code> 形式暴露给上层
const PROVIDER_CUSTOM_HEADERS_SCHEMA = z
  .any()
  .transform((val, ctx) => {
    if (val === undefined) return undefined;
    if (val === null) return null;
    const result = normalizeCustomHeadersRecord(val);
    if (!result.ok) {
      ctx.addIssue({
        code: z.ZodIssueCode.custom,
        message: `custom_headers_${result.code}`,
      });
      return z.NEVER;
    }
    return result.value;
  })
  .optional();

// 共享：New API 系统访问令牌。去掉首尾空白后为空时归一化为 null（清空）
const PROVIDER_NEW_API_ACCESS_TOKEN_SCHEMA = z
  .string()
  .trim()
  .max(NEW_API_ACCESS_TOKEN_MAX_LENGTH, "系统访问令牌长度超出限制")
  .transform((value) => (value === "" ? null : value))
  .nullable()
  .optional();

// 共享：New API 用户 ID，旧版本 New API 要求与系统访问令牌一起提供
const PROVIDER_NEW_API_USER_ID_SCHEMA = z
  .number()
  .int("用户 ID 必须是整数")
  .min(1, "用户 ID 必须大于 0")
  .max(NEW_API_USER_ID_MAX, "用户 ID 超出整数范围")
  .nullable()
  .optional();

/**
 * 服务商创建数据验证schema
 */
export const CreateProviderSchema = z
  .object({
    name: z.string().min(1, "服务商名称不能为空").max(64, "服务商名称不能超过64个字符"),
    url: z.string().url("请输入有效的URL地址").max(255, "URL长度不能超过255个字符"),
    key: z.string().min(1, "API密钥不能为空").max(PROVIDER_KEY_MAX_LENGTH, "API密钥长度超出限制"),
    new_api_access_token: PROVIDER_NEW_API_ACCESS_TOKEN_SCHEMA,
    new_api_user_id: PROVIDER_NEW_API_USER_ID_SCHEMA,
    // 数据库字段命名：下划线
    is_enabled: z.boolean().optional().default(PROVIDER_DEFAULTS.IS_ENABLED),
    weight: z
      .number()
      .int("权重必须是整数")
      .min(PROVIDER_LIMITS.WEIGHT.MIN, "权重不能小于 1")
      .max(PROVIDER_LIMITS.WEIGHT.MAX, "权重不能超过 100")
      .optional()
      .default(PROVIDER_DEFAULTS.WEIGHT),
    priority: z
      .number()
      .int("优先级必须是整数")
      .min(0, "优先级不能为负数")
      .max(2147483647, "优先级超出整数范围")
      .optional()
      .default(0),
    group_priorities: z
      .record(z.string(), z.number().int().min(0).max(2147483647))
      .nullable()
      .optional()
      .default(null),
    cost_multiplier: z.coerce.number().min(0, "成本倍率不能为负数").optional().default(1.0),
    group_tag: z.string().max(255, "分组标签不能超过255个字符").nullable().optional(),
    // Codex 支持:供应商类型和模型重定向
    provider_type: z
      .enum(["claude", "claude-auth", "codex", "gemini", "gemini-cli", "openai-compatible"])
      .optional()
      .default("claude"),
    preserve_client_ip: z.boolean().optional().default(false),
    disable_session_reuse: z.boolean().optional().default(false),
    model_redirects: PROVIDER_MODEL_REDIRECT_RULES_SCHEMA,
    // Scheduled active time window (HH:mm format)
    active_time_start: z
      .string()
      .regex(/^([01][0-9]|2[0-3]):[0-5][0-9]$/, "active_time_start must be HH:mm format")
      .nullable()
      .optional(),
    active_time_end: z
      .string()
      .regex(/^([01][0-9]|2[0-3]):[0-5][0-9]$/, "active_time_end must be HH:mm format")
      .nullable()
      .optional(),
    allowed_models: PROVIDER_ALLOWED_MODEL_RULES_SCHEMA,
    allowed_clients: OPTIONAL_CLIENT_PATTERN_ARRAY_WITH_DEFAULT_SCHEMA,
    blocked_clients: OPTIONAL_CLIENT_PATTERN_ARRAY_WITH_DEFAULT_SCHEMA,
    // MCP 透传配置
    mcp_passthrough_type: z.enum(["none", "minimax", "glm", "custom"]).optional().default("none"),
    mcp_passthrough_url: z
      .string()
      .max(512, "MCP透传URL长度不能超过512个字符")
      .url("请输入有效的URL地址")
      .nullable()
      .optional(),
    // 金额限流配置
    limit_5h_usd: z.coerce
      .number()
      .min(0, "5小时消费上限不能为负数")
      .max(10000, "5小时消费上限不能超过10000美元")
      .nullable()
      .optional(),
    limit_5h_reset_mode: z.enum(["fixed", "rolling"]).optional().default("rolling"),
    limit_daily_usd: z.coerce
      .number()
      .min(0, "每日消费上限不能为负数")
      .max(10000, "每日消费上限不能超过10000美元")
      .nullable()
      .optional(),
    daily_reset_mode: z.enum(["fixed", "rolling"]).optional().default("fixed"),
    daily_reset_time: z
      .string()
      .regex(/^([01]?[0-9]|2[0-3]):[0-5][0-9]$/, "重置时间格式必须为 HH:mm")
      .optional()
      .default("00:00"),
    limit_weekly_usd: z.coerce
      .number()
      .min(0, "周消费上限不能为负数")
      .max(50000, "周消费上限不能超过50000美元")
      .nullable()
      .optional(),
    limit_monthly_usd: z.coerce
      .number()
      .min(0, "月消费上限不能为负数")
      .max(200000, "月消费上限不能超过200000美元")
      .nullable()
      .optional(),
    limit_total_usd: z.coerce
      .number()
      .min(0, "总消费上限不能为负数")
      .max(10000000, "总消费上限不能超过10000000美元")
      .nullable()
      .optional(),
    limit_concurrent_sessions: z.coerce
      .number()
      .int("并发Session上限必须是整数")
      .min(0, "并发Session上限不能为负数")
      .max(1000, "并发Session上限不能超过1000")
      .optional()
      .default(0),
    cache_ttl_preference: CACHE_TTL_PREFERENCE.optional().default("inherit"),
    swap_cache_ttl_billing: z.boolean().optional().default(false),
    context_1m_preference: CONTEXT_1M_PREFERENCE.nullable().optional(),
    codex_reasoning_effort_preference:
      CODEX_REASONING_EFFORT_PREFERENCE.optional().default("inherit"),
    codex_reasoning_summary_preference:
      CODEX_REASONING_SUMMARY_PREFERENCE.optional().default("inherit"),
    codex_text_verbosity_preference: CODEX_TEXT_VERBOSITY_PREFERENCE.optional().default("inherit"),
    codex_parallel_tool_calls_preference:
      CODEX_PARALLEL_TOOL_CALLS_PREFERENCE.optional().default("inherit"),
    codex_image_generation_preference: CODEX_IMAGE_GENERATION_PREFERENCE.nullable()
      .optional()
      .default("inherit"),
    codex_service_tier_preference: CODEX_SERVICE_TIER_PREFERENCE.optional().default("inherit"),
    anthropic_max_tokens_preference: ANTHROPIC_MAX_TOKENS_PREFERENCE.optional().default("inherit"),
    anthropic_thinking_budget_preference:
      ANTHROPIC_THINKING_BUDGET_PREFERENCE.optional().default("inherit"),
    anthropic_adaptive_thinking: ANTHROPIC_ADAPTIVE_THINKING_CONFIG,
    gemini_google_search_preference: GEMINI_GOOGLE_SEARCH_PREFERENCE.optional().default("inherit"),
    max_retry_attempts: z.coerce
      .number()
      .int("重试次数必须是整数")
      .min(PROVIDER_LIMITS.MAX_RETRY_ATTEMPTS.MIN, "重试次数不能少于1次")
      .max(PROVIDER_LIMITS.MAX_RETRY_ATTEMPTS.MAX, "重试次数不能超过10次")
      .nullable()
      .optional(),
    // 熔断器配置
    circuit_breaker_failure_threshold: z.coerce
      .number()
      .int("失败阈值必须是整数")
      .min(0, "失败阈值不能为负数")
      .optional(),
    circuit_breaker_open_duration: z.coerce
      .number()
      .int("熔断时长必须是整数")
      .min(1000, "熔断时长不能少于1秒")
      .max(86400000, "熔断时长不能超过24小时")
      .optional(),
    circuit_breaker_half_open_success_threshold: z.coerce
      .number()
      .int("恢复阈值必须是整数")
      .min(1, "恢复阈值不能少于1次")
      .max(10, "恢复阈值不能超过10次")
      .optional(),
    // 代理配置
    proxy_url: z.string().max(512, "代理地址长度不能超过512个字符").nullable().optional(),
    proxy_fallback_to_direct: z.boolean().optional().default(false),
    // 静态自定义请求头
    custom_headers: PROVIDER_CUSTOM_HEADERS_SCHEMA,
    // 超时配置（毫秒）
    // 注意：0 表示禁用超时（Infinity）
    first_byte_timeout_streaming_ms: z
      .union([
        z.literal(0), // 0 = 禁用超时
        z.coerce
          .number()
          .int("流式首字节超时必须是整数")
          .min(
            PROVIDER_TIMEOUT_LIMITS.FIRST_BYTE_TIMEOUT_STREAMING_MS.MIN,
            "流式首字节超时不能少于1秒"
          )
          .max(
            PROVIDER_TIMEOUT_LIMITS.FIRST_BYTE_TIMEOUT_STREAMING_MS.MAX,
            "流式首字节超时不能超过180秒"
          ),
      ])
      .optional(),
    streaming_idle_timeout_ms: z
      .union([
        z.literal(0), // 0 = 禁用超时
        z.coerce
          .number()
          .int("流式静默期超时必须是整数")
          .min(PROVIDER_TIMEOUT_LIMITS.STREAMING_IDLE_TIMEOUT_MS.MIN, "流式静默期超时不能少于60秒")
          .max(
            PROVIDER_TIMEOUT_LIMITS.STREAMING_IDLE_TIMEOUT_MS.MAX,
            "流式静默期超时不能超过600秒"
          ),
      ])
      .optional(),
    request_timeout_non_streaming_ms: z
      .union([
        z.literal(0), // 0 = 禁用超时
        z.coerce
          .number()
          .int("非流式总超时必须是整数")
          .min(
            PROVIDER_TIMEOUT_LIMITS.REQUEST_TIMEOUT_NON_STREAMING_MS.MIN,
            "非流式总超时不能少于60秒"
          )
          .max(
            PROVIDER_TIMEOUT_LIMITS.REQUEST_TIMEOUT_NON_STREAMING_MS.MAX,
            "非流式总超时不能超过1800秒"
          ),
      ])
      .optional(),
    // 供应商官网地址
    website_url: z
      .string()
      .url("请输入有效的URL地址")
      .max(512, "URL长度不能超过512个字符")
      .nullable()
      .optional(),
    favicon_url: z.string().max(512, "Favicon URL长度不能超过512个字符").nullable().optional(),
    // 废弃字段（保留向后兼容，不再验证范围）
    tpm: z.number().int().nullable().optional(),
    rpm: z.number().int().nullable().optional(),
    rpd: z.number().int().nullable().optional(),
    cc: z.number().int().nullable().optional(),
  })
  .superRefine((data, ctx) => {
    const maxTokens = data.anthropic_max_tokens_preference;
    const budget = data.anthropic_thinking_budget_preference;
    if (maxTokens && maxTokens !== "inherit" && budget && budget !== "inherit") {
      const maxTokensNum = Number.parseInt(maxTokens, 10);
      const budgetNum = Number.parseInt(budget, 10);
      if (budgetNum >= maxTokensNum) {
        ctx.addIssue({
          code: z.ZodIssueCode.custom,
          message: "thinking.budget_tokens must be less than max_tokens",
          path: ["anthropic_thinking_budget_preference"],
        });
      }
    }
    // active_time_start and active_time_end must be both set or both null
    const hasStart = data.active_time_start != null;
    const hasEnd = data.active_time_end != null;
    if (hasStart !== hasEnd) {
      ctx.addIssue({
        code: z.ZodIssueCode.custom,
        message: "active_time_start and active_time_end must be both set or both cleared",
        path: [hasStart ? "active_time_end" : "active_time_start"],
      });
    }
    if (hasStart && hasEnd && data.active_time_start === data.active_time_end) {
      ctx.addIssue({
        code: z.ZodIssueCode.custom,
        message: "active_time_start and active_time_end must not be the same",
        path: ["active_time_end"],
      });
    }
  });

/**
 * 服务商更新数据验证schema
 */
export const UpdateProviderSchema = z
  .object({
    name: z.string().min(1).max(64).optional(),
    url: z.string().url().max(255).optional(),
    key: z
      .string()
      .min(1, "API密钥不能为空")
      .max(PROVIDER_KEY_MAX_LENGTH, "API密钥长度超出限制")
      .optional(),
    new_api_access_token: PROVIDER_NEW_API_ACCESS_TOKEN_SCHEMA,
    new_api_user_id: PROVIDER_NEW_API_USER_ID_SCHEMA,
    is_enabled: z.boolean().optional(),
    weight: z
      .number()
      .int("权重必须是整数")
      .min(PROVIDER_LIMITS.WEIGHT.MIN, "权重不能小于 1")
      .max(PROVIDER_LIMITS.WEIGHT.MAX, "权重不能超过 100")
      .optional(),
    priority: z
      .number()
      .int("优先级必须是整数")
      .min(0, "优先级不能为负数")
      .max(2147483647, "优先级超出整数范围")
      .optional(),
    group_priorities: z
      .record(z.string(), z.number().int().min(0).max(2147483647))
      .nullable()
      .optional(),
    cost_multiplier: z.coerce.number().min(0, "成本倍率不能为负数").optional(),
    group_tag: z.string().max(255, "分组标签不能超过255个字符").nullable().optional(),
    // Codex 支持:供应商类型和模型重定向
    provider_type: z
      .enum(["claude", "claude-auth", "codex", "gemini", "gemini-cli", "openai-compatible"])
      .optional(),
    preserve_client_ip: z.boolean().optional(),
    disable_session_reuse: z.boolean().optional(),
    model_redirects: PROVIDER_MODEL_REDIRECT_RULES_SCHEMA,
    active_time_start: z
      .string()
      .regex(/^([01][0-9]|2[0-3]):[0-5][0-9]$/, "active_time_start must be HH:mm format")
      .nullable()
      .optional(),
    active_time_end: z
      .string()
      .regex(/^([01][0-9]|2[0-3]):[0-5][0-9]$/, "active_time_end must be HH:mm format")
      .nullable()
      .optional(),
    allowed_models: PROVIDER_ALLOWED_MODEL_RULES_SCHEMA,
    allowed_clients: OPTIONAL_CLIENT_PATTERN_ARRAY_SCHEMA,
    blocked_clients: OPTIONAL_CLIENT_PATTERN_ARRAY_SCHEMA,
    // MCP 透传配置
    mcp_passthrough_type: z.enum(["none", "minimax", "glm", "custom"]).optional(),
    mcp_passthrough_url: z
      .string()
      .max(512, "MCP透传URL长度不能超过512个字符")
      .url("请输入有效的URL地址")
      .nullable()
      .optional(),
    // 金额限流配置
    limit_5h_usd: z.coerce
      .number()
      .min(0, "5小时消费上限不能为负数")
      .max(10000, "5小时消费上限不能超过10000美元")
      .nullable()
      .optional(),
    limit_5h_reset_mode: z.enum(["fixed", "rolling"]).optional(),
    limit_daily_usd: z.coerce
      .number()
      .min(0, "每日消费上限不能为负数")
      .max(10000, "每日消费上限不能超过10000美元")
      .nullable()
      .optional(),
    daily_reset_mode: z.enum(["fixed", "rolling"]).optional(),
    daily_reset_time: z
      .string()
      .regex(/^([01]?[0-9]|2[0-3]):[0-5][0-9]$/, "重置时间格式必须为 HH:mm")
      .optional(),
    limit_weekly_usd: z.coerce
      .number()
      .min(0, "周消费上限不能为负数")
      .max(50000, "周消费上限不能超过50000美元")
      .nullable()
      .optional(),
    limit_monthly_usd: z.coerce
      .number()
      .min(0, "月消费上限不能为负数")
      .max(200000, "月消费上限不能超过200000美元")
      .nullable()
      .optional(),
    limit_total_usd: z.coerce
      .number()
      .min(0, "总消费上限不能为负数")
      .max(10000000, "总消费上限不能超过10000000美元")
      .nullable()
      .optional(),
    limit_concurrent_sessions: z.coerce
      .number()
      .int("并发Session上限必须是整数")
      .min(0, "并发Session上限不能为负数")
      .max(1000, "并发Session上限不能超过1000")
      .optional(),
    cache_ttl_preference: CACHE_TTL_PREFERENCE.optional(),
    swap_cache_ttl_billing: z.boolean().optional(),
    context_1m_preference: CONTEXT_1M_PREFERENCE.nullable().optional(),
    codex_reasoning_effort_preference: CODEX_REASONING_EFFORT_PREFERENCE.optional(),
    codex_reasoning_summary_preference: CODEX_REASONING_SUMMARY_PREFERENCE.optional(),
    codex_text_verbosity_preference: CODEX_TEXT_VERBOSITY_PREFERENCE.optional(),
    codex_parallel_tool_calls_preference: CODEX_PARALLEL_TOOL_CALLS_PREFERENCE.optional(),
    codex_image_generation_preference: CODEX_IMAGE_GENERATION_PREFERENCE.nullable().optional(),
    codex_service_tier_preference: CODEX_SERVICE_TIER_PREFERENCE.optional(),
    anthropic_max_tokens_preference: ANTHROPIC_MAX_TOKENS_PREFERENCE.optional(),
    anthropic_thinking_budget_preference: ANTHROPIC_THINKING_BUDGET_PREFERENCE.optional(),
    anthropic_adaptive_thinking: ANTHROPIC_ADAPTIVE_THINKING_CONFIG,
    gemini_google_search_preference: GEMINI_GOOGLE_SEARCH_PREFERENCE.optional(),
    max_retry_attempts: z.coerce
      .number()
      .int("重试次数必须是整数")
      .min(PROVIDER_LIMITS.MAX_RETRY_ATTEMPTS.MIN, "重试次数不能少于1次")
      .max(PROVIDER_LIMITS.MAX_RETRY_ATTEMPTS.MAX, "重试次数不能超过10次")
      .nullable()
      .optional(),
    // 熔断器配置
    circuit_breaker_failure_threshold: z.coerce
      .number()
      .int("失败阈值必须是整数")
      .min(0, "失败阈值不能为负数")
      .optional(),
    circuit_breaker_open_duration: z.coerce
      .number()
      .int("熔断时长必须是整数")
      .min(1000, "熔断时长不能少于1秒")
      .max(86400000, "熔断时长不能超过24小时")
      .optional(),
    circuit_breaker_half_open_success_threshold: z.coerce
      .number()
      .int("恢复阈值必须是整数")
      .min(1, "恢复阈值不能少于1次")
      .max(10, "恢复阈值不能超过10次")
      .optional(),
    // 代理配置
    proxy_url: z.string().max(512, "代理地址长度不能超过512个字符").nullable().optional(),
    proxy_fallback_to_direct: z.boolean().optional(),
    // 静态自定义请求头
    custom_headers: PROVIDER_CUSTOM_HEADERS_SCHEMA,
    // 超时配置（毫秒）
    // 注意：0 表示禁用超时（Infinity）
    first_byte_timeout_streaming_ms: z
      .union([
        z.literal(0), // 0 = 禁用超时
        z.coerce
          .number()
          .int("流式首字节超时必须是整数")
          .min(
            PROVIDER_TIMEOUT_LIMITS.FIRST_BYTE_TIMEOUT_STREAMING_MS.MIN,
            "流式首字节超时不能少于1秒"
          )
          .max(
            PROVIDER_TIMEOUT_LIMITS.FIRST_BYTE_TIMEOUT_STREAMING_MS.MAX,
            "流式首字节超时不能超过180秒"
          ),
      ])
      .optional(),
    streaming_idle_timeout_ms: z
      .union([
        z.literal(0), // 0 = 禁用超时
        z.coerce
          .number()
          .int("流式静默期超时必须是整数")
          .min(PROVIDER_TIMEOUT_LIMITS.STREAMING_IDLE_TIMEOUT_MS.MIN, "流式静默期超时不能少于60秒")
          .max(
            PROVIDER_TIMEOUT_LIMITS.STREAMING_IDLE_TIMEOUT_MS.MAX,
            "流式静默期超时不能超过600秒"
          ),
      ])
      .optional(),
    request_timeout_non_streaming_ms: z
      .union([
        z.literal(0), // 0 = 禁用超时
        z.coerce
          .number()
          .int("非流式总超时必须是整数")
          .min(
            PROVIDER_TIMEOUT_LIMITS.REQUEST_TIMEOUT_NON_STREAMING_MS.MIN,
            "非流式总超时不能少于60秒"
          )
          .max(
            PROVIDER_TIMEOUT_LIMITS.REQUEST_TIMEOUT_NON_STREAMING_MS.MAX,
            "非流式总超时不能超过1800秒"
          ),
      ])
      .optional(),
    // 供应商官网地址
    website_url: z
      .string()
      .url("请输入有效的URL地址")
      .max(512, "URL长度不能超过512个字符")
      .nullable()
      .optional(),
    favicon_url: z.string().max(512, "Favicon URL长度不能超过512个字符").nullable().optional(),
    // 废弃字段（保留向后兼容，不再验证范围）
    tpm: z.number().int().nullable().optional(),
    rpm: z.number().int().nullable().optional(),
    rpd: z.number().int().nullable().optional(),
    cc: z.number().int().nullable().optional(),
  })
  .refine((obj) => Object.keys(obj).length > 0, { message: "更新内容为空" })
  .superRefine((data, ctx) => {
    const maxTokens = data.anthropic_max_tokens_preference;
    const budget = data.anthropic_thinking_budget_preference;
    if (maxTokens && maxTokens !== "inherit" && budget && budget !== "inherit") {
      const maxTokensNum = Number.parseInt(maxTokens, 10);
      const budgetNum = Number.parseInt(budget, 10);
      if (budgetNum >= maxTokensNum) {
        ctx.addIssue({
          code: z.ZodIssueCode.custom,
          message: "thinking.budget_tokens must be less than max_tokens",
          path: ["anthropic_thinking_budget_preference"],
        });
      }
    }
    // active_time_start and active_time_end must be both set or both null
    const hasStart = data.active_time_start != null;
    const hasEnd = data.active_time_end != null;
    if (hasStart !== hasEnd) {
      ctx.addIssue({
        code: z.ZodIssueCode.custom,
        message: "active_time_start and active_time_end must be both set or both cleared",
        path: [hasStart ? "active_time_end" : "active_time_start"],
      });
    }
    if (hasStart && hasEnd && data.active_time_start === data.active_time_end) {
      ctx.addIssue({
        code: z.ZodIssueCode.custom,
        message: "active_time_start and active_time_end must not be the same",
        path: ["active_time_end"],
      });
    }
  });

/**
 * 系统设置更新数据验证schema
 * 注意：所有字段均为可选，支持部分更新
 */
export const UpdateSystemSettingsSchema = z
  .object({
    siteTitle: z
      .string()
      .min(1, "站点标题不能为空")
      .max(128, "站点标题不能超过128个字符")
      .optional(),
    allowGlobalUsageView: z.boolean().optional(),
    currencyDisplay: z
      .enum(
        Object.keys(CURRENCY_CONFIG) as [
          keyof typeof CURRENCY_CONFIG,
          ...Array<keyof typeof CURRENCY_CONFIG>,
        ],
        { message: "不支持的货币类型" }
      )
      .optional(),
    // 计费模型来源配置（可选）
    billingModelSource: z
      .enum(["original", "redirected"], { message: "不支持的计费模型来源" })
      .optional(),
    codexPriorityBillingSource: z
      .enum(["requested", "actual"], { message: "不支持的 Codex Priority 计费来源" })
      .optional(),
    // 系统时区配置（可选）
    // 必须是有效的 IANA 时区标识符（如 "Asia/Shanghai", "America/New_York"）
    timezone: z
      .string()
      .refine((val) => isValidIANATimezone(val), {
        message: "无效的时区标识符，请使用 IANA 时区格式（如 Asia/Shanghai）",
      })
      .nullable()
      .optional(),
    // 日志清理配置（可选）
    enableAutoCleanup: z.boolean().optional(),
    cleanupRetentionDays: z.coerce
      .number()
      .int("保留天数必须是整数")
      .min(1, "保留天数不能少于1天")
      .max(365, "保留天数不能超过365天")
      .optional(),
    cleanupSchedule: z.string().min(1, "执行时间不能为空").optional(),
    cleanupBatchSize: z.coerce
      .number()
      .int("批量大小必须是整数")
      .min(1000, "批量大小不能少于1000")
      .max(100000, "批量大小不能超过100000")
      .optional(),
    // 客户端版本检查配置（可选）
    enableClientVersionCheck: z.boolean().optional(),
    // 供应商不可用时是否返回详细错误信息（可选）
    verboseProviderError: z.boolean().optional(),
    // 标准代理错误响应是否透传安全脱敏后的上游错误 message（可选）
    passThroughUpstreamErrorMessage: z.boolean().optional(),
    // 启用 HTTP/2 连接供应商（可选）
    enableHttp2: z.boolean().optional(),
    enableCompressionProbe: z.boolean().optional(),
    // 非成功请求按 token 用量计费（可选；默认关闭）
    billNonSuccessfulRequests: z.boolean().optional(),
    // 供应商竞速输家计费（可选；默认开启）
    billHedgeLosers: z.boolean().optional(),
    // Legacy streaming hedge concurrency cap (inclusive of the primary attempt).
    legacyHedgeMaxInFlight: z.preprocess(
      (value) => (typeof value === "string" && value.trim() !== "" ? Number(value.trim()) : value),
      z
        .number(LEGACY_HEDGE_MAX_IN_FLIGHT_INVALID_ERROR_CODE)
        .int(LEGACY_HEDGE_MAX_IN_FLIGHT_INVALID_ERROR_CODE)
        .min(1, LEGACY_HEDGE_MAX_IN_FLIGHT_INVALID_ERROR_CODE)
        .max(4, LEGACY_HEDGE_MAX_IN_FLIGHT_INVALID_ERROR_CODE)
        .optional()
    ),
    // Bounded streaming Discovery（默认关闭；启用前需满足总窗口约束）
    discoveryEnabled: z.boolean().optional(),
    discoveryConcurrency: z.coerce
      .number()
      .int(DISCOVERY_SETTINGS_INVALID_ERROR_CODE)
      .min(DISCOVERY_FIELD_LIMITS.discoveryConcurrency[0], DISCOVERY_SETTINGS_INVALID_ERROR_CODE)
      .max(DISCOVERY_FIELD_LIMITS.discoveryConcurrency[1], DISCOVERY_SETTINGS_INVALID_ERROR_CODE)
      .optional(),
    maxDiscoveryRounds: z.coerce
      .number()
      .int(DISCOVERY_SETTINGS_INVALID_ERROR_CODE)
      .min(DISCOVERY_FIELD_LIMITS.maxDiscoveryRounds[0], DISCOVERY_SETTINGS_INVALID_ERROR_CODE)
      .max(DISCOVERY_FIELD_LIMITS.maxDiscoveryRounds[1], DISCOVERY_SETTINGS_INVALID_ERROR_CODE)
      .optional(),
    discoverySlaMs: z.coerce
      .number()
      .int(DISCOVERY_SETTINGS_INVALID_ERROR_CODE)
      .min(DISCOVERY_FIELD_LIMITS.discoverySlaMs[0], DISCOVERY_SETTINGS_INVALID_ERROR_CODE)
      .max(DISCOVERY_FIELD_LIMITS.discoverySlaMs[1], DISCOVERY_SETTINGS_INVALID_ERROR_CODE)
      .optional(),
    stickySlaMs: z.coerce
      .number()
      .int(DISCOVERY_SETTINGS_INVALID_ERROR_CODE)
      .min(DISCOVERY_FIELD_LIMITS.stickySlaMs[0], DISCOVERY_SETTINGS_INVALID_ERROR_CODE)
      .max(DISCOVERY_FIELD_LIMITS.stickySlaMs[1], DISCOVERY_SETTINGS_INVALID_ERROR_CODE)
      .optional(),
    racingTotalTimeoutMs: z.coerce
      .number()
      .int(DISCOVERY_SETTINGS_INVALID_ERROR_CODE)
      .min(DISCOVERY_FIELD_LIMITS.racingTotalTimeoutMs[0], DISCOVERY_SETTINGS_INVALID_ERROR_CODE)
      .max(DISCOVERY_FIELD_LIMITS.racingTotalTimeoutMs[1], DISCOVERY_SETTINGS_INVALID_ERROR_CODE)
      .optional(),
    stickyTimeoutCooldownMs: z.coerce
      .number()
      .int(DISCOVERY_SETTINGS_INVALID_ERROR_CODE)
      .min(DISCOVERY_FIELD_LIMITS.stickyTimeoutCooldownMs[0], DISCOVERY_SETTINGS_INVALID_ERROR_CODE)
      .max(DISCOVERY_FIELD_LIMITS.stickyTimeoutCooldownMs[1], DISCOVERY_SETTINGS_INVALID_ERROR_CODE)
      .optional(),
    // 启用 OpenAI Responses WebSocket 支持（可选，仅 Codex 类型供应商生效）
    enableOpenaiResponsesWebsocket: z.boolean().optional(),
    // 高并发模式（可选）
    enableHighConcurrencyMode: z.boolean().optional(),
    // 可选拦截 Anthropic Warmup 请求（可选）
    interceptAnthropicWarmupRequests: z.boolean().optional(),
    // thinking signature 整流器（可选）
    enableThinkingSignatureRectifier: z.boolean().optional(),
    // thinking budget 整流器（可选）
    enableThinkingBudgetRectifier: z.boolean().optional(),
    // thinking effort 冲突整流器（可选）
    enableThinkingEffortConflictRectifier: z.boolean().optional(),
    // Gemini function id 整流器（可选）
    enableGeminiFunctionIdRectifier: z.boolean().optional(),
    // billing header 整流器（可选）
    enableBillingHeaderRectifier: z.boolean().optional(),
    // Response API input 整流器（可选）
    enableResponseInputRectifier: z.boolean().optional(),
    // DeepSeek Responses reasoning 整流器（可选）
    enableDeepSeekResponsesReasoningRectifier: z.boolean().optional(),
    // 非对话端点跨供应商 fallback（可选）
    allowNonConversationEndpointProviderFallback: z.boolean().optional(),
    // Fake 流式输出白名单（可选）。空数组表示显式禁用；缺省 → 使用默认四个图像生成模型。
    fakeStreamingWhitelist: z
      .array(
        z.object({
          model: z
            .string()
            .min(1, "model 不能为空")
            .max(200, "model 不能超过 200 个字符")
            .transform((value) => value.trim())
            .refine((value) => value.length > 0, { message: "model 不能为空" }),
          groupTags: z
            .array(
              z
                .string()
                .min(1)
                .transform((value) => value.trim())
                .refine((value) => value.length > 0, { message: "groupTag 不能为空" })
            )
            .default([])
            .transform((tags) => Array.from(new Set(tags))),
        })
      )
      .superRefine((entries, ctx) => {
        const seen = new Set<string>();
        for (let index = 0; index < entries.length; index += 1) {
          const model = entries[index].model;
          if (seen.has(model)) {
            ctx.addIssue({
              code: z.ZodIssueCode.custom,
              message: `fakeStreamingWhitelist 模型重复: ${model}`,
              path: [index, "model"],
            });
          }
          seen.add(model);
        }
      })
      .optional(),
    // F1 流式内容门控模式（可选）
    streamGateMode: z
      .enum(["off", "shadow", "enforce"], { message: "不支持的流式门控模式" })
      .optional(),
    // 忽略客户端 Session ID（可选）
    affinityIgnoreClientSessionId: z.boolean().optional(),
    // 内存准入（可选）
    enableMemoryAdmission: z.boolean().optional(),
    // F2 Replay 响应缓存与复用（可选；null = 跟随环境变量）
    replayEnabled: z.boolean().nullable().optional(),
    // F2 Replay 完成 payload 可重放窗口(分钟)
    replayCacheTtlMinutes: z.coerce
      .number()
      .int(REPLAY_CACHE_TTL_INVALID_ERROR_CODE)
      .min(REPLAY_CACHE_TTL_MINUTES_MIN, REPLAY_CACHE_TTL_INVALID_ERROR_CODE)
      .max(REPLAY_CACHE_TTL_MINUTES_MAX, REPLAY_CACHE_TTL_INVALID_ERROR_CODE)
      .optional(),
    // F3b 最长前缀匹配缓存模拟（可选；null = 跟随环境变量）
    cacheEffectivenessEnabled: z.boolean().nullable().optional(),
    // Codex Session ID 补全（可选）
    enableCodexSessionIdCompletion: z.boolean().optional(),
    // Claude metadata.user_id 注入（可选）
    enableClaudeMetadataUserIdInjection: z.boolean().optional(),
    // 响应整流（可选）
    enableResponseFixer: z.boolean().optional(),
    responseFixerConfig: z
      .object({
        fixTruncatedJson: z.boolean().optional(),
        fixSseFormat: z.boolean().optional(),
        fixEncoding: z.boolean().optional(),
        maxJsonDepth: z.coerce.number().int("maxJsonDepth 必须是整数").min(1).max(2000).optional(),
        maxFixSize: z.coerce
          .number()
          .int("maxFixSize 必须是整数")
          .min(1024)
          .max(10 * 1024 * 1024)
          .optional(),
      })
      .partial()
      .optional(),

    // Quota lease settings
    quotaDbRefreshIntervalSeconds: z.coerce
      .number()
      .int("DB refresh interval must be an integer")
      .min(1, "DB refresh interval cannot be less than 1 second")
      .max(300, "DB refresh interval cannot exceed 300 seconds")
      .optional(),
    quotaLeasePercent5h: z.coerce
      .number()
      .min(0, "Lease percent cannot be negative")
      .max(1, "Lease percent cannot exceed 1")
      .optional(),
    quotaLeasePercentDaily: z.coerce
      .number()
      .min(0, "Lease percent cannot be negative")
      .max(1, "Lease percent cannot exceed 1")
      .optional(),
    quotaLeasePercentWeekly: z.coerce
      .number()
      .min(0, "Lease percent cannot be negative")
      .max(1, "Lease percent cannot exceed 1")
      .optional(),
    quotaLeasePercentMonthly: z.coerce
      .number()
      .min(0, "Lease percent cannot be negative")
      .max(1, "Lease percent cannot exceed 1")
      .optional(),
    quotaLeaseCapUsd: z.coerce
      .number()
      .min(0, "Lease cap cannot be negative")
      .nullable()
      .optional(),
    publicStatusWindowHours: z.coerce
      .number()
      .int("PUBLIC_STATUS_WINDOW_INVALID_INT")
      .min(1, "PUBLIC_STATUS_WINDOW_TOO_SMALL")
      .max(MAX_PUBLIC_STATUS_RANGE_HOURS, "PUBLIC_STATUS_WINDOW_TOO_LARGE")
      .optional(),
    publicStatusAggregationIntervalMinutes: z.coerce
      .number()
      .int("PUBLIC_STATUS_INTERVAL_INVALID_INT")
      .refine(
        (value) =>
          PUBLIC_STATUS_INTERVAL_OPTIONS.includes(
            value as (typeof PUBLIC_STATUS_INTERVAL_OPTIONS)[number]
          ),
        {
          message: "PUBLIC_STATUS_INTERVAL_INVALID",
        }
      )
      .optional(),

    // 客户端 IP 提取链（可选；null 表示使用内置默认）
    ipExtractionConfig: z
      .union([
        z.null(),
        z.object({
          headers: z.array(
            z.object({
              name: z.string(),
              pick: XFF_PICK_SCHEMA.optional(),
            })
          ),
        }),
      ])
      .optional(),
    // 是否启用 IP 归属地查询（可选）
    ipGeoLookupEnabled: z.boolean().optional(),
  })
  .superRefine((data, ctx) => {
    const values = [
      data.racingTotalTimeoutMs,
      data.stickySlaMs,
      data.maxDiscoveryRounds,
      data.discoverySlaMs,
    ];
    if (values.every((value) => value !== undefined)) {
      const requiredWindow = data.stickySlaMs! + data.maxDiscoveryRounds! * data.discoverySlaMs!;
      if (data.racingTotalTimeoutMs! < requiredWindow) {
        ctx.addIssue({
          code: z.ZodIssueCode.custom,
          path: ["racingTotalTimeoutMs"],
          message: DISCOVERY_WINDOW_INVALID_ERROR_CODE,
        });
      }
    }
  });

// 导出类型推断

export const anthropicMaxTokensPreferenceSchema = ANTHROPIC_MAX_TOKENS_PREFERENCE;
export const anthropicThinkingBudgetPreferenceSchema = ANTHROPIC_THINKING_BUDGET_PREFERENCE;
export const anthropicAdaptiveThinkingConfigSchema = ANTHROPIC_ADAPTIVE_THINKING_CONFIG;
