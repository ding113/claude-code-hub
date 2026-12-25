export const DEEPSEEK_RESPONSES_REASONING_RECTIFIER_MIGRATION_REQUIRED_ERROR_CODE =
  "DEEPSEEK_RESPONSES_REASONING_RECTIFIER_MIGRATION_REQUIRED";

export class DeepSeekResponsesReasoningRectifierMigrationRequiredError extends Error {
  readonly errorCode = DEEPSEEK_RESPONSES_REASONING_RECTIFIER_MIGRATION_REQUIRED_ERROR_CODE;

  constructor() {
    super(
      "system_settings 表缺少 enable_deepseek_responses_reasoning_rectifier 列，请执行数据库迁移以升级数据库结构。"
    );
    this.name = "DeepSeekResponsesReasoningRectifierMigrationRequiredError";
  }
}

export function getDeepSeekResponsesReasoningRectifierMigrationErrorCode(
  error: unknown
): string | null {
  if (error instanceof DeepSeekResponsesReasoningRectifierMigrationRequiredError) {
    return error.errorCode;
  }
  if (
    error &&
    typeof error === "object" &&
    (error as { errorCode?: unknown }).errorCode ===
      DEEPSEEK_RESPONSES_REASONING_RECTIFIER_MIGRATION_REQUIRED_ERROR_CODE
  ) {
    return DEEPSEEK_RESPONSES_REASONING_RECTIFIER_MIGRATION_REQUIRED_ERROR_CODE;
  }
  return null;
}
