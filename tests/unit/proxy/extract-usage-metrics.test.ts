import { describe, it, expect } from "vitest";

// 由于 extractUsageMetrics 是内部函数，需要通过 parseUsageFromResponseText 间接测试
// 或者将其导出用于测试
// 这里我们通过构造 JSON 响应来测试 parseUsageFromResponseText

import { parseUsageFromResponseText } from "@/app/v1/_lib/proxy/response-handler";

describe("extractUsageMetrics", () => {
  describe("基本 token 提取", () => {
    it("应正确提取 input_tokens 和 output_tokens", () => {
      const response = JSON.stringify({
        usage: {
          input_tokens: 1000,
          output_tokens: 500,
        },
      });

      const result = parseUsageFromResponseText(response, "claude");

      expect(result.usageMetrics).not.toBeNull();
      expect(result.usageMetrics?.input_tokens).toBe(1000);
      expect(result.usageMetrics?.output_tokens).toBe(500);
    });

    it("空值或非对象应返回 null", () => {
      expect(parseUsageFromResponseText("", "claude").usageMetrics).toBeNull();
      expect(parseUsageFromResponseText("null", "claude").usageMetrics).toBeNull();
      expect(parseUsageFromResponseText('"string"', "claude").usageMetrics).toBeNull();
    });
  });

  describe("Claude 嵌套格式 (cache_creation.ephemeral_*)", () => {
    it("应从 cache_creation 嵌套对象提取 5m 和 1h token", () => {
      const response = JSON.stringify({
        usage: {
          input_tokens: 1000,
          output_tokens: 500,
          cache_creation_input_tokens: 800,
          cache_creation: {
            ephemeral_5m_input_tokens: 300,
            ephemeral_1h_input_tokens: 500,
          },
          cache_read_input_tokens: 200,
        },
      });

      const result = parseUsageFromResponseText(response, "claude");

      expect(result.usageMetrics).not.toBeNull();
      expect(result.usageMetrics?.cache_creation_input_tokens).toBe(800);
      expect(result.usageMetrics?.cache_creation_5m_input_tokens).toBe(300);
      expect(result.usageMetrics?.cache_creation_1h_input_tokens).toBe(500);
      expect(result.usageMetrics?.cache_read_input_tokens).toBe(200);
      expect(result.usageMetrics?.cache_ttl).toBe("mixed");
    });

    it("只有 5m 时应推断 cache_ttl 为 5m", () => {
      const response = JSON.stringify({
        usage: {
          cache_creation_input_tokens: 300,
          cache_creation: {
            ephemeral_5m_input_tokens: 300,
          },
        },
      });

      const result = parseUsageFromResponseText(response, "claude");

      expect(result.usageMetrics?.cache_creation_5m_input_tokens).toBe(300);
      expect(result.usageMetrics?.cache_creation_1h_input_tokens).toBeUndefined();
      expect(result.usageMetrics?.cache_ttl).toBe("5m");
    });

    it("只有 1h 时应推断 cache_ttl 为 1h", () => {
      const response = JSON.stringify({
        usage: {
          cache_creation_input_tokens: 500,
          cache_creation: {
            ephemeral_1h_input_tokens: 500,
          },
        },
      });

      const result = parseUsageFromResponseText(response, "claude");

      expect(result.usageMetrics?.cache_creation_1h_input_tokens).toBe(500);
      expect(result.usageMetrics?.cache_creation_5m_input_tokens).toBeUndefined();
      expect(result.usageMetrics?.cache_ttl).toBe("1h");
    });
  });

  describe("旧 relay 格式 (claude_cache_creation_*)", () => {
    it("应从旧 relay 字段提取 5m 和 1h token", () => {
      const response = JSON.stringify({
        usage: {
          input_tokens: 1000,
          output_tokens: 500,
          cache_creation_input_tokens: 800,
          claude_cache_creation_5_m_tokens: 300,
          claude_cache_creation_1_h_tokens: 500,
          cache_read_input_tokens: 200,
        },
      });

      const result = parseUsageFromResponseText(response, "claude");

      expect(result.usageMetrics?.cache_creation_5m_input_tokens).toBe(300);
      expect(result.usageMetrics?.cache_creation_1h_input_tokens).toBe(500);
      expect(result.usageMetrics?.cache_ttl).toBe("mixed");
    });

    it("嵌套格式应优先于旧 relay 格式", () => {
      const response = JSON.stringify({
        usage: {
          cache_creation: {
            ephemeral_5m_input_tokens: 100,
            ephemeral_1h_input_tokens: 200,
          },
          claude_cache_creation_5_m_tokens: 999,
          claude_cache_creation_1_h_tokens: 888,
        },
      });

      const result = parseUsageFromResponseText(response, "claude");

      // 嵌套格式优先
      expect(result.usageMetrics?.cache_creation_5m_input_tokens).toBe(100);
      expect(result.usageMetrics?.cache_creation_1h_input_tokens).toBe(200);
    });
  });

  describe("顶层扁平格式 (cache_creation_5m_input_tokens)", () => {
    it("应从顶层扁平字段提取 5m 和 1h token", () => {
      const response = JSON.stringify({
        usage: {
          input_tokens: 1000,
          output_tokens: 500,
          cache_creation_input_tokens: 800,
          cache_creation_5m_input_tokens: 300,
          cache_creation_1h_input_tokens: 500,
          cache_read_input_tokens: 200,
        },
      });

      const result = parseUsageFromResponseText(response, "claude");

      expect(result.usageMetrics?.cache_creation_input_tokens).toBe(800);
      expect(result.usageMetrics?.cache_creation_5m_input_tokens).toBe(300);
      expect(result.usageMetrics?.cache_creation_1h_input_tokens).toBe(500);
      expect(result.usageMetrics?.cache_read_input_tokens).toBe(200);
      expect(result.usageMetrics?.cache_ttl).toBe("mixed");
    });

    it("只有顶层 5m 时应正确提取并推断 TTL", () => {
      const response = JSON.stringify({
        usage: {
          cache_creation_input_tokens: 300,
          cache_creation_5m_input_tokens: 300,
        },
      });

      const result = parseUsageFromResponseText(response, "claude");

      expect(result.usageMetrics?.cache_creation_5m_input_tokens).toBe(300);
      expect(result.usageMetrics?.cache_ttl).toBe("5m");
    });

    it("只有顶层 1h 时应正确提取并推断 TTL", () => {
      const response = JSON.stringify({
        usage: {
          cache_creation_input_tokens: 500,
          cache_creation_1h_input_tokens: 500,
        },
      });

      const result = parseUsageFromResponseText(response, "claude");

      expect(result.usageMetrics?.cache_creation_1h_input_tokens).toBe(500);
      expect(result.usageMetrics?.cache_ttl).toBe("1h");
    });

    it("嵌套格式应优先于顶层扁平格式", () => {
      const response = JSON.stringify({
        usage: {
          cache_creation: {
            ephemeral_5m_input_tokens: 100,
            ephemeral_1h_input_tokens: 200,
          },
          cache_creation_5m_input_tokens: 999,
          cache_creation_1h_input_tokens: 888,
        },
      });

      const result = parseUsageFromResponseText(response, "claude");

      // 嵌套格式优先
      expect(result.usageMetrics?.cache_creation_5m_input_tokens).toBe(100);
      expect(result.usageMetrics?.cache_creation_1h_input_tokens).toBe(200);
    });

    it("顶层扁平格式应优先于旧 relay 格式", () => {
      const response = JSON.stringify({
        usage: {
          cache_creation_5m_input_tokens: 300,
          cache_creation_1h_input_tokens: 500,
          claude_cache_creation_5_m_tokens: 999,
          claude_cache_creation_1_h_tokens: 888,
        },
      });

      const result = parseUsageFromResponseText(response, "claude");

      // 顶层扁平格式优先于旧 relay 格式
      expect(result.usageMetrics?.cache_creation_5m_input_tokens).toBe(300);
      expect(result.usageMetrics?.cache_creation_1h_input_tokens).toBe(500);
    });

    it("三种格式同时存在时应按优先级提取", () => {
      const response = JSON.stringify({
        usage: {
          cache_creation: {
            ephemeral_5m_input_tokens: 100,
            ephemeral_1h_input_tokens: 200,
          },
          cache_creation_5m_input_tokens: 300,
          cache_creation_1h_input_tokens: 400,
          claude_cache_creation_5_m_tokens: 500,
          claude_cache_creation_1_h_tokens: 600,
        },
      });

      const result = parseUsageFromResponseText(response, "claude");

      // 嵌套格式最优先
      expect(result.usageMetrics?.cache_creation_5m_input_tokens).toBe(100);
      expect(result.usageMetrics?.cache_creation_1h_input_tokens).toBe(200);
      expect(result.usageMetrics?.cache_ttl).toBe("mixed");
    });
  });

  describe("cache_creation_input_tokens 自动计算", () => {
    it("当 cache_creation_input_tokens 缺失时应自动计算总量", () => {
      const response = JSON.stringify({
        usage: {
          cache_creation: {
            ephemeral_5m_input_tokens: 300,
            ephemeral_1h_input_tokens: 500,
          },
        },
      });

      const result = parseUsageFromResponseText(response, "claude");

      expect(result.usageMetrics?.cache_creation_input_tokens).toBe(800);
    });

    it("顶层扁平格式缺失 cache_creation_input_tokens 时应自动计算总量", () => {
      const response = JSON.stringify({
        usage: {
          cache_creation_5m_input_tokens: 400,
          cache_creation_1h_input_tokens: 600,
        },
      });

      const result = parseUsageFromResponseText(response, "claude");

      expect(result.usageMetrics?.cache_creation_input_tokens).toBe(1000);
      expect(result.usageMetrics?.cache_creation_5m_input_tokens).toBe(400);
      expect(result.usageMetrics?.cache_creation_1h_input_tokens).toBe(600);
    });

    it("混合回退：嵌套缺失某字段时顶层扁平补齐", () => {
      const response = JSON.stringify({
        usage: {
          cache_creation: {
            ephemeral_5m_input_tokens: 200,
            // 缺失 ephemeral_1h_input_tokens
          },
          cache_creation_1h_input_tokens: 300, // 顶层扁平补齐
        },
      });

      const result = parseUsageFromResponseText(response, "claude");

      // 5m 来自嵌套，1h 来自顶层扁平
      expect(result.usageMetrics?.cache_creation_5m_input_tokens).toBe(200);
      expect(result.usageMetrics?.cache_creation_1h_input_tokens).toBe(300);
      expect(result.usageMetrics?.cache_creation_input_tokens).toBe(500);
      expect(result.usageMetrics?.cache_ttl).toBe("mixed");
    });

    it("当 cache_creation_input_tokens 存在时不应覆盖", () => {
      const response = JSON.stringify({
        usage: {
          cache_creation_input_tokens: 1000,
          cache_creation: {
            ephemeral_5m_input_tokens: 300,
            ephemeral_1h_input_tokens: 500,
          },
        },
      });

      const result = parseUsageFromResponseText(response, "claude");

      // 保留原值
      expect(result.usageMetrics?.cache_creation_input_tokens).toBe(1000);
    });
  });

  describe("Gemini 格式支持", () => {
    it("应正确提取 Gemini usage 字段", () => {
      const response = JSON.stringify({
        usageMetadata: {
          promptTokenCount: 1000,
          candidatesTokenCount: 500,
          cachedContentTokenCount: 200,
        },
      });

      const result = parseUsageFromResponseText(response, "gemini");

      expect(result.usageMetrics).not.toBeNull();
      // input_tokens = promptTokenCount - cachedContentTokenCount
      expect(result.usageMetrics?.input_tokens).toBe(800);
      expect(result.usageMetrics?.output_tokens).toBe(500);
      expect(result.usageMetrics?.cache_read_input_tokens).toBe(200);
    });

    it("应正确处理 Gemini thoughtsTokenCount", () => {
      const response = JSON.stringify({
        usageMetadata: {
          promptTokenCount: 1000,
          candidatesTokenCount: 500,
          thoughtsTokenCount: 100,
        },
      });

      const result = parseUsageFromResponseText(response, "gemini");

      // output_tokens = candidatesTokenCount + thoughtsTokenCount
      expect(result.usageMetrics?.output_tokens).toBe(600);
    });

    it("应从 candidatesTokensDetails 提取 IMAGE modality tokens", () => {
      const response = JSON.stringify({
        usageMetadata: {
          promptTokenCount: 326,
          candidatesTokenCount: 2340,
          candidatesTokensDetails: [
            { modality: "IMAGE", tokenCount: 2000 },
            { modality: "TEXT", tokenCount: 340 },
          ],
        },
      });

      const result = parseUsageFromResponseText(response, "gemini");

      expect(result.usageMetrics?.output_image_tokens).toBe(2000);
      expect(result.usageMetrics?.output_tokens).toBe(340);
    });

    it("应从 promptTokensDetails 提取 IMAGE modality tokens", () => {
      const response = JSON.stringify({
        usageMetadata: {
          promptTokenCount: 886,
          candidatesTokenCount: 500,
          promptTokensDetails: [
            { modality: "TEXT", tokenCount: 326 },
            { modality: "IMAGE", tokenCount: 560 },
          ],
        },
      });

      const result = parseUsageFromResponseText(response, "gemini");

      expect(result.usageMetrics?.input_image_tokens).toBe(560);
      expect(result.usageMetrics?.input_tokens).toBe(326);
    });

    it("promptTokensDetails 与 cachedContentTokenCount 同时存在时不应重复计入缓存 tokens", () => {
      // Gemini 的 promptTokensDetails 各 modality 之和等于 promptTokenCount（已含缓存部分）
      const response = JSON.stringify({
        usageMetadata: {
          promptTokenCount: 1000,
          candidatesTokenCount: 50,
          cachedContentTokenCount: 800,
          promptTokensDetails: [{ modality: "TEXT", tokenCount: 1000 }],
        },
      });

      const result = parseUsageFromResponseText(response, "gemini");

      expect(result.usageMetrics?.input_tokens).toBe(200);
      expect(result.usageMetrics?.cache_read_input_tokens).toBe(800);
    });

    it("缓存 tokens 超出 TEXT 部分时应从 IMAGE 部分扣除剩余", () => {
      const response = JSON.stringify({
        usageMetadata: {
          promptTokenCount: 900,
          candidatesTokenCount: 50,
          cachedContentTokenCount: 600,
          promptTokensDetails: [
            { modality: "TEXT", tokenCount: 100 },
            { modality: "IMAGE", tokenCount: 800 },
          ],
        },
      });

      const result = parseUsageFromResponseText(response, "gemini");

      expect(result.usageMetrics?.input_tokens).toBe(0);
      expect(result.usageMetrics?.input_image_tokens).toBe(300);
      expect(result.usageMetrics?.cache_read_input_tokens).toBe(600);
    });

    describe("cacheTokensDetails 按 modality 扣除缓存", () => {
      it.each([
        {
          name: "缓存全部为 IMAGE 时只扣除 IMAGE",
          prompt: { TEXT: 1000, IMAGE: 800 },
          cached: 600,
          cacheDetails: { IMAGE: 600 },
          expected: { text: 1000, image: 200 },
        },
        {
          name: "缓存同时包含 TEXT 与 IMAGE 时分别扣除",
          prompt: { TEXT: 1000, IMAGE: 800 },
          cached: 700,
          cacheDetails: { TEXT: 200, IMAGE: 500 },
          expected: { text: 800, image: 300 },
        },
        {
          name: "modality 大小写不敏感",
          prompt: { TEXT: 1000, IMAGE: 800 },
          cached: 600,
          cacheDetails: { image: 600 },
          expected: { text: 1000, image: 200 },
        },
        {
          name: "非 IMAGE 的 modality 与 promptTokensDetails 一样归入 TEXT",
          prompt: { TEXT: 100, AUDIO: 500, IMAGE: 800 },
          cached: 700,
          cacheDetails: { AUDIO: 400, DOCUMENT: 100, IMAGE: 200 },
          expected: { text: 100, image: 600 },
        },
        {
          name: "明细之和小于缓存总量时，剩余部分按 TEXT 优先分摊",
          prompt: { TEXT: 1000, IMAGE: 800 },
          cached: 600,
          cacheDetails: { IMAGE: 400 },
          expected: { text: 800, image: 400 },
        },
        {
          name: "明细之和大于缓存总量时，扣除量不超过缓存总量",
          prompt: { TEXT: 1000, IMAGE: 800 },
          cached: 600,
          cacheDetails: { TEXT: 500, IMAGE: 500 },
          expected: { text: 500, image: 700 },
        },
        {
          name: "明细超出对应 modality 的 prompt tokens 时不应为负",
          prompt: { TEXT: 1000, IMAGE: 300 },
          cached: 600,
          cacheDetails: { IMAGE: 600 },
          expected: { text: 700, image: undefined },
        },
        {
          name: "明细为空数组时回退到 TEXT 优先",
          prompt: { TEXT: 1000, IMAGE: 800 },
          cached: 600,
          cacheDetails: {},
          expected: { text: 400, image: 800 },
        },
      ])("$name", ({ prompt, cached, cacheDetails, expected }) => {
        const toDetails = (tokens: Record<string, number>) =>
          Object.entries(tokens).map(([modality, tokenCount]) => ({ modality, tokenCount }));
        const promptTokenCount = Object.values(prompt).reduce((sum, count) => sum + count, 0);

        const response = JSON.stringify({
          usageMetadata: {
            promptTokenCount,
            candidatesTokenCount: 50,
            cachedContentTokenCount: cached,
            promptTokensDetails: toDetails(prompt),
            cacheTokensDetails: toDetails(cacheDetails),
          },
        });

        const metrics = parseUsageFromResponseText(response, "gemini").usageMetrics;

        expect(metrics?.input_tokens).toBe(expected.text);
        expect(metrics?.input_image_tokens).toBe(expected.image);
        expect(metrics?.cache_read_input_tokens).toBe(cached);
        expect((metrics?.input_tokens ?? 0) + (metrics?.input_image_tokens ?? 0) + cached).toBe(
          promptTokenCount
        );
      });
    });

    it("cacheTokensDetails 含 null 条目或非字符串 modality 时不丢失整段用量", () => {
      const response = JSON.stringify({
        usageMetadata: {
          promptTokenCount: 1800,
          candidatesTokenCount: 50,
          cachedContentTokenCount: 600,
          promptTokensDetails: [
            { modality: "TEXT", tokenCount: 1000 },
            { modality: "IMAGE", tokenCount: 800 },
          ],
          cacheTokensDetails: [
            null,
            { modality: 7, tokenCount: 100 },
            { modality: "IMAGE", tokenCount: 500 },
          ],
        },
      });

      const metrics = parseUsageFromResponseText(response, "gemini").usageMetrics;

      expect(metrics?.input_tokens).toBe(900);
      expect(metrics?.input_image_tokens).toBe(300);
      expect(metrics?.cache_read_input_tokens).toBe(600);
    });

    it("应正确解析混合输入输出的完整 usage", () => {
      const response = JSON.stringify({
        usageMetadata: {
          promptTokenCount: 357,
          candidatesTokenCount: 2100,
          totalTokenCount: 2580,
          promptTokensDetails: [
            { modality: "TEXT", tokenCount: 99 },
            { modality: "IMAGE", tokenCount: 258 },
          ],
          candidatesTokensDetails: [{ modality: "IMAGE", tokenCount: 2000 }],
          thoughtsTokenCount: 123,
        },
      });

      const result = parseUsageFromResponseText(response, "gemini");

      expect(result.usageMetrics?.input_tokens).toBe(99);
      expect(result.usageMetrics?.input_image_tokens).toBe(258);
      // output_tokens = (candidatesTokenCount - IMAGE详情) + thoughtsTokenCount
      // = (2100 - 2000) + 123 = 223
      expect(result.usageMetrics?.output_tokens).toBe(223);
      expect(result.usageMetrics?.output_image_tokens).toBe(2000);
    });

    it("应处理只有 IMAGE modality 的 candidatesTokensDetails", () => {
      const response = JSON.stringify({
        usageMetadata: {
          promptTokenCount: 100,
          candidatesTokenCount: 2000,
          candidatesTokensDetails: [{ modality: "IMAGE", tokenCount: 2000 }],
        },
      });

      const result = parseUsageFromResponseText(response, "gemini");

      expect(result.usageMetrics?.output_image_tokens).toBe(2000);
      // candidatesTokenCount = 2000, IMAGE = 2000, 未分类 = 0
      expect(result.usageMetrics?.output_tokens).toBe(0);
    });

    it("应计算 candidatesTokenCount 与 details 的差值作为未分类 TEXT", () => {
      const response = JSON.stringify({
        usageMetadata: {
          promptTokenCount: 326,
          candidatesTokenCount: 2340,
          candidatesTokensDetails: [{ modality: "IMAGE", tokenCount: 2000 }],
          thoughtsTokenCount: 337,
        },
      });

      const result = parseUsageFromResponseText(response, "gemini");

      // 未分类 = 2340 - 2000 = 340
      // output_tokens = 340 + 337 (thoughts) = 677
      expect(result.usageMetrics?.output_tokens).toBe(677);
      expect(result.usageMetrics?.output_image_tokens).toBe(2000);
    });

    it("应处理缺失 candidatesTokensDetails 的情况（向后兼容）", () => {
      const response = JSON.stringify({
        usageMetadata: {
          promptTokenCount: 1000,
          candidatesTokenCount: 500,
        },
      });

      const result = parseUsageFromResponseText(response, "gemini");

      expect(result.usageMetrics?.output_tokens).toBe(500);
      expect(result.usageMetrics?.output_image_tokens).toBeUndefined();
      expect(result.usageMetrics?.input_image_tokens).toBeUndefined();
    });

    it("应处理空的 candidatesTokensDetails 数组", () => {
      const response = JSON.stringify({
        usageMetadata: {
          promptTokenCount: 1000,
          candidatesTokenCount: 500,
          candidatesTokensDetails: [],
        },
      });

      const result = parseUsageFromResponseText(response, "gemini");

      expect(result.usageMetrics?.output_tokens).toBe(500);
      expect(result.usageMetrics?.output_image_tokens).toBeUndefined();
    });

    it("应处理 candidatesTokensDetails 中无效 tokenCount 的情况", () => {
      const response = JSON.stringify({
        usageMetadata: {
          promptTokenCount: 1000,
          candidatesTokenCount: 500,
          candidatesTokensDetails: [
            { modality: "TEXT" },
            { modality: "IMAGE", tokenCount: null },
            { modality: "TEXT", tokenCount: -1 },
          ],
        },
      });

      const result = parseUsageFromResponseText(response, "gemini");

      // 无效数据不应覆盖原始 candidatesTokenCount
      expect(result.usageMetrics?.output_tokens).toBe(500);
      expect(result.usageMetrics?.output_image_tokens).toBeUndefined();
    });

    it("应处理 modality 大小写变体", () => {
      const response = JSON.stringify({
        usageMetadata: {
          promptTokenCount: 100,
          candidatesTokenCount: 2340,
          candidatesTokensDetails: [
            { modality: "image", tokenCount: 2000 },
            { modality: "Image", tokenCount: 100 },
            { modality: "TEXT", tokenCount: 240 },
          ],
        },
      });

      const result = parseUsageFromResponseText(response, "gemini");

      expect(result.usageMetrics?.output_image_tokens).toBe(2100);
      expect(result.usageMetrics?.output_tokens).toBe(240);
    });

    it("Gemini 官方 embedContent 响应无 usageMetadata 时应保持保守语义", () => {
      const response = JSON.stringify({
        embedding: {
          values: [0.1, 0.2, 0.3],
        },
      });

      const result = parseUsageFromResponseText(response, "gemini");

      expect(result.usageMetrics).toBeNull();
    });

    it("Gemini 官方 countTokens 响应只有 totalTokens 时不应伪造 usage", () => {
      const response = JSON.stringify({
        totalTokens: 128,
      });

      const result = parseUsageFromResponseText(response, "gemini");

      expect(result.usageMetrics).toBeNull();
    });
  });

  describe("OpenAI Response API 格式", () => {
    it("应从 input_tokens_details.cached_tokens 提取缓存读取", () => {
      const response = JSON.stringify({
        usage: {
          input_tokens: 1000,
          output_tokens: 500,
          input_tokens_details: {
            cached_tokens: 200,
          },
        },
      });

      const result = parseUsageFromResponseText(response, "openai");

      expect(result.usageMetrics?.cache_read_input_tokens).toBe(200);
    });

    it("顶层 cache_read_input_tokens 应优先于嵌套格式", () => {
      const response = JSON.stringify({
        usage: {
          input_tokens: 1000,
          cache_read_input_tokens: 300,
          input_tokens_details: {
            cached_tokens: 200,
          },
        },
      });

      const result = parseUsageFromResponseText(response, "openai");

      // 顶层优先
      expect(result.usageMetrics?.cache_read_input_tokens).toBe(300);
    });

    it("应从 Chat Completions 的 prompt_tokens_details.cached_tokens 提取缓存读取", () => {
      const response = JSON.stringify({
        usage: {
          prompt_tokens: 1000,
          completion_tokens: 500,
          prompt_tokens_details: {
            cached_tokens: 200,
          },
        },
      });

      const result = parseUsageFromResponseText(response, "openai");

      expect(result.usageMetrics?.cache_read_input_tokens).toBe(200);
    });

    it("顶层 cache_read_input_tokens 应优先于 Chat Completions 嵌套格式", () => {
      const response = JSON.stringify({
        usage: {
          prompt_tokens: 1000,
          cache_read_input_tokens: 300,
          prompt_tokens_details: {
            cached_tokens: 200,
          },
        },
      });

      const result = parseUsageFromResponseText(response, "openai");

      expect(result.usageMetrics?.cache_read_input_tokens).toBe(300);
    });

    it("应支持 OpenAI embeddings 响应的 prompt-only usage", () => {
      const response = JSON.stringify({
        object: "list",
        data: [{ object: "embedding", embedding: [0.1, 0.2], index: 0 }],
        usage: {
          prompt_tokens: 12,
          total_tokens: 12,
        },
      });

      const result = parseUsageFromResponseText(response, "openai");

      expect(result.usageMetrics?.input_tokens).toBe(12);
      expect(result.usageMetrics?.output_tokens).toBeUndefined();
    });
  });

  describe("SSE 流式响应解析", () => {
    it("应正确合并 message_start 和 message_delta 的 usage", () => {
      // 模拟 Claude SSE 流式响应
      const sseResponse = [
        "event: message_start",
        'data: {"type":"message_start","message":{"usage":{"input_tokens":1000,"cache_creation_input_tokens":500,"cache_creation":{"ephemeral_5m_input_tokens":200,"ephemeral_1h_input_tokens":300},"cache_read_input_tokens":100}}}',
        "",
        "event: message_delta",
        'data: {"type":"message_delta","usage":{"output_tokens":800}}',
        "",
      ].join("\n");

      const result = parseUsageFromResponseText(sseResponse, "claude");

      expect(result.usageMetrics).not.toBeNull();
      expect(result.usageMetrics?.input_tokens).toBe(1000);
      expect(result.usageMetrics?.output_tokens).toBe(800);
      expect(result.usageMetrics?.cache_creation_input_tokens).toBe(500);
      expect(result.usageMetrics?.cache_creation_5m_input_tokens).toBe(200);
      expect(result.usageMetrics?.cache_creation_1h_input_tokens).toBe(300);
      expect(result.usageMetrics?.cache_read_input_tokens).toBe(100);
    });

    it("message_delta 的值应优先于 message_start", () => {
      const sseResponse = [
        "event: message_start",
        'data: {"type":"message_start","message":{"usage":{"input_tokens":100,"output_tokens":50}}}',
        "",
        "event: message_delta",
        'data: {"type":"message_delta","usage":{"input_tokens":1000,"output_tokens":500}}',
        "",
      ].join("\n");

      const result = parseUsageFromResponseText(sseResponse, "claude");

      // message_delta 优先
      expect(result.usageMetrics?.input_tokens).toBe(1000);
      expect(result.usageMetrics?.output_tokens).toBe(500);
    });

    it("message_start 的 cache 细分应补充 message_delta 缺失的字段", () => {
      const sseResponse = [
        "event: message_start",
        'data: {"type":"message_start","message":{"usage":{"cache_creation":{"ephemeral_5m_input_tokens":200,"ephemeral_1h_input_tokens":300}}}}',
        "",
        "event: message_delta",
        'data: {"type":"message_delta","usage":{"input_tokens":1000,"output_tokens":500,"cache_creation_input_tokens":500}}',
        "",
      ].join("\n");

      const result = parseUsageFromResponseText(sseResponse, "claude");

      // message_delta 的值
      expect(result.usageMetrics?.input_tokens).toBe(1000);
      expect(result.usageMetrics?.output_tokens).toBe(500);
      expect(result.usageMetrics?.cache_creation_input_tokens).toBe(500);
      // message_start 补充的细分字段
      expect(result.usageMetrics?.cache_creation_5m_input_tokens).toBe(200);
      expect(result.usageMetrics?.cache_creation_1h_input_tokens).toBe(300);
    });
  });

  describe("Codex provider 特殊处理", () => {
    it("Codex 应从 input_tokens 中减去 cached_tokens", () => {
      const response = JSON.stringify({
        usage: {
          input_tokens: 1000,
          output_tokens: 500,
          cache_read_input_tokens: 300,
        },
      });

      const result = parseUsageFromResponseText(response, "codex");

      // adjustUsageForProviderType 会调整 input_tokens
      expect(result.usageMetrics?.input_tokens).toBe(700); // 1000 - 300
      expect(result.usageMetrics?.cache_read_input_tokens).toBe(300);
    });
  });

  describe("边界情况", () => {
    it("应处理所有值为 0 的情况", () => {
      const response = JSON.stringify({
        usage: {
          input_tokens: 0,
          output_tokens: 0,
          cache_creation_input_tokens: 0,
          cache_read_input_tokens: 0,
        },
      });

      const result = parseUsageFromResponseText(response, "claude");

      expect(result.usageMetrics).not.toBeNull();
      expect(result.usageMetrics?.input_tokens).toBe(0);
      expect(result.usageMetrics?.output_tokens).toBe(0);
    });

    it("应处理部分字段缺失的情况", () => {
      const response = JSON.stringify({
        usage: {
          input_tokens: 1000,
        },
      });

      const result = parseUsageFromResponseText(response, "claude");

      expect(result.usageMetrics?.input_tokens).toBe(1000);
      expect(result.usageMetrics?.output_tokens).toBeUndefined();
      expect(result.usageMetrics?.cache_creation_input_tokens).toBeUndefined();
    });

    it("应处理无效的 JSON", () => {
      const result = parseUsageFromResponseText("invalid json", "claude");

      expect(result.usageMetrics).toBeNull();
    });

    it("应处理空的 usage 对象", () => {
      const response = JSON.stringify({
        usage: {},
      });

      const result = parseUsageFromResponseText(response, "claude");

      expect(result.usageMetrics).toBeNull();
    });
  });

  describe("OpenAI chat completion format (prompt_tokens/completion_tokens)", () => {
    it("should extract prompt_tokens as input_tokens", () => {
      const response = JSON.stringify({
        usage: {
          prompt_tokens: 100,
          completion_tokens: 50,
          total_tokens: 150,
        },
      });

      const result = parseUsageFromResponseText(response, "openai");

      expect(result.usageMetrics).not.toBeNull();
      expect(result.usageMetrics?.input_tokens).toBe(100);
      expect(result.usageMetrics?.output_tokens).toBe(50);
    });

    it("should extract completion_tokens as output_tokens", () => {
      const response = JSON.stringify({
        usage: {
          completion_tokens: 200,
        },
      });

      const result = parseUsageFromResponseText(response, "openai");

      expect(result.usageMetrics).not.toBeNull();
      expect(result.usageMetrics?.output_tokens).toBe(200);
    });

    it("should prefer input_tokens over prompt_tokens (Claude format priority)", () => {
      const response = JSON.stringify({
        usage: {
          input_tokens: 500,
          output_tokens: 300,
          prompt_tokens: 100,
          completion_tokens: 50,
        },
      });

      const result = parseUsageFromResponseText(response, "openai");

      expect(result.usageMetrics?.input_tokens).toBe(500);
      expect(result.usageMetrics?.output_tokens).toBe(300);
    });

    it("should handle OpenAI streaming chunk with usage in final event", () => {
      const sse = [
        'data: {"id":"chatcmpl-1","object":"chat.completion.chunk","created":1234567890,"model":"gpt-4","choices":[{"index":0,"delta":{"role":"assistant","content":"Hi"}}]}',
        "",
        'data: {"id":"chatcmpl-1","object":"chat.completion.chunk","created":1234567890,"model":"gpt-4","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":33,"completion_tokens":31,"total_tokens":64}}',
        "",
        "data: [DONE]",
      ].join("\n");

      const result = parseUsageFromResponseText(sse, "openai");

      expect(result.usageMetrics).not.toBeNull();
      expect(result.usageMetrics?.input_tokens).toBe(33);
      expect(result.usageMetrics?.output_tokens).toBe(31);
    });

    it("should handle OpenAI completion_tokens_details (reasoning_tokens)", () => {
      const response = JSON.stringify({
        usage: {
          prompt_tokens: 66,
          completion_tokens: 57,
          total_tokens: 123,
          completion_tokens_details: {
            reasoning_tokens: 0,
          },
        },
      });

      const result = parseUsageFromResponseText(response, "openai-compatible");

      expect(result.usageMetrics).not.toBeNull();
      expect(result.usageMetrics?.input_tokens).toBe(66);
      expect(result.usageMetrics?.output_tokens).toBe(57);
    });
  });

  describe("openai-compatible cached_tokens subset normalization", () => {
    it("should keep top-level cache creation disjoint while subtracting cached input", () => {
      const response = JSON.stringify({
        usage: {
          input_tokens: 1000,
          cache_creation_input_tokens: 200,
          input_tokens_details: {
            cached_tokens: 300,
            cache_write_tokens: 50,
          },
        },
      });

      const result = parseUsageFromResponseText(response, "openai-compatible");

      expect(result.usageMetrics?.input_tokens).toBe(700);
      expect(result.usageMetrics?.cache_creation_input_tokens).toBe(200);
      expect(result.usageMetrics?.cache_read_input_tokens).toBe(300);
    });

    it("should keep TTL-derived cache creation disjoint", () => {
      const response = JSON.stringify({
        usage: {
          input_tokens: 1000,
          cache_creation: {
            ephemeral_5m_input_tokens: 200,
          },
          input_tokens_details: {
            cached_tokens: 300,
          },
        },
      });

      const result = parseUsageFromResponseText(response, "openai-compatible");

      expect(result.usageMetrics?.input_tokens).toBe(700);
      expect(result.usageMetrics?.cache_creation_input_tokens).toBe(200);
      expect(result.usageMetrics?.cache_creation_5m_input_tokens).toBe(200);
      expect(result.usageMetrics?.cache_read_input_tokens).toBe(300);
    });

    it("should subtract nested cache_write_tokens without cached_tokens", () => {
      const response = JSON.stringify({
        usage: {
          input_tokens: 1000,
          input_tokens_details: {
            cache_write_tokens: 200,
          },
        },
      });

      const result = parseUsageFromResponseText(response, "openai-compatible");

      expect(result.usageMetrics?.input_tokens).toBe(800);
      expect(result.usageMetrics?.cache_creation_input_tokens).toBe(200);
      expect(result.usageMetrics?.cache_read_input_tokens).toBeUndefined();
    });

    it("should keep nested cache_write_tokens disjoint for providers outside the allow-list", () => {
      const response = JSON.stringify({
        usage: {
          input_tokens: 1000,
          input_tokens_details: {
            cache_write_tokens: 200,
          },
        },
      });

      const result = parseUsageFromResponseText(response, "openai");

      expect(result.usageMetrics?.input_tokens).toBe(1000);
      expect(result.usageMetrics?.cache_creation_input_tokens).toBe(200);
    });

    it("should ignore exponent-overflow cache buckets during input normalization", () => {
      const response =
        '{"usage":{"input_tokens":1000,"cache_read_input_tokens":1e400,"input_tokens_details":{"cache_write_tokens":1e400}}}';

      const result = parseUsageFromResponseText(response, "openai-compatible");

      expect(result.usageMetrics?.input_tokens).toBe(1000);
    });

    it("should subtract Chat Completions cached_tokens from input_tokens (non-stream)", () => {
      const response = JSON.stringify({
        usage: {
          prompt_tokens: 2006,
          completion_tokens: 300,
          total_tokens: 2306,
          prompt_tokens_details: {
            cached_tokens: 1920,
          },
        },
      });

      const result = parseUsageFromResponseText(response, "openai-compatible");

      expect(result.usageMetrics).not.toBeNull();
      expect(result.usageMetrics?.input_tokens).toBe(86);
      expect(result.usageMetrics?.cache_read_input_tokens).toBe(1920);
      expect(result.usageMetrics?.output_tokens).toBe(300);
    });

    it("should subtract Responses input_tokens_details.cached_tokens from input_tokens (non-stream)", () => {
      const response = JSON.stringify({
        usage: {
          input_tokens: 2322,
          output_tokens: 1158,
          input_tokens_details: {
            cached_tokens: 2176,
          },
        },
      });

      const result = parseUsageFromResponseText(response, "openai-compatible");

      expect(result.usageMetrics).not.toBeNull();
      expect(result.usageMetrics?.input_tokens).toBe(146);
      expect(result.usageMetrics?.cache_read_input_tokens).toBe(2176);
      expect(result.usageMetrics?.output_tokens).toBe(1158);
    });

    it("should extract Responses cache_write_tokens and exclude both cache buckets from input", () => {
      const response = JSON.stringify({
        usage: {
          input_tokens: 240951,
          input_tokens_details: {
            cached_tokens: 240128,
            cache_write_tokens: 740,
          },
          output_tokens: 58,
        },
      });

      const result = parseUsageFromResponseText(response, "codex");

      expect(result.usageMetrics).not.toBeNull();
      expect(result.usageMetrics?.input_tokens).toBe(83);
      expect(result.usageMetrics?.cache_creation_input_tokens).toBe(740);
      expect(result.usageMetrics?.cache_read_input_tokens).toBe(240128);
      expect(result.usageMetrics?.output_tokens).toBe(58);
    });

    it("should extract Chat Completions cache_write_tokens", () => {
      const response = JSON.stringify({
        usage: {
          prompt_tokens: 2006,
          completion_tokens: 300,
          prompt_tokens_details: {
            cached_tokens: 1920,
            cache_write_tokens: 40,
          },
        },
      });

      const result = parseUsageFromResponseText(response, "openai-compatible");

      expect(result.usageMetrics?.input_tokens).toBe(46);
      expect(result.usageMetrics?.cache_creation_input_tokens).toBe(40);
      expect(result.usageMetrics?.cache_read_input_tokens).toBe(1920);
    });

    it("should extract cache_write_tokens from an SSE final usage chunk", () => {
      const sse = [
        'data: {"id":"chatcmpl-cache-write","choices":[{"index":0,"delta":{"content":"Hi"}}]}',
        "",
        'data: {"id":"chatcmpl-cache-write","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":2006,"completion_tokens":300,"prompt_tokens_details":{"cached_tokens":1920,"cache_write_tokens":40}}}',
        "",
        "data: [DONE]",
      ].join("\n");

      const result = parseUsageFromResponseText(sse, "openai-compatible");

      expect(result.usageMetrics?.input_tokens).toBe(46);
      expect(result.usageMetrics?.cache_creation_input_tokens).toBe(40);
      expect(result.usageMetrics?.cache_read_input_tokens).toBe(1920);
      expect(result.usageMetrics?.output_tokens).toBe(300);
    });

    it("should preserve top-level cache_creation_input_tokens over nested cache_write_tokens", () => {
      const response = JSON.stringify({
        usage: {
          input_tokens: 1000,
          cache_creation_input_tokens: 0,
          input_tokens_details: {
            cached_tokens: 300,
            cache_write_tokens: 200,
          },
        },
      });

      const result = parseUsageFromResponseText(response, "openai-compatible");

      expect(result.usageMetrics?.input_tokens).toBe(700);
      expect(result.usageMetrics?.cache_creation_input_tokens).toBe(0);
      expect(result.usageMetrics?.cache_read_input_tokens).toBe(300);
    });

    it("should not infer cache-write tokens when cache_write_tokens is absent", () => {
      const response = JSON.stringify({
        usage: {
          input_tokens: 240951,
          input_tokens_details: {
            cached_tokens: 240128,
          },
          output_tokens: 58,
        },
      });

      const result = parseUsageFromResponseText(response, "codex");

      expect(result.usageMetrics?.input_tokens).toBe(823);
      expect(result.usageMetrics?.cache_creation_input_tokens).toBeUndefined();
    });

    it("should ignore invalid nested cache_write_tokens", () => {
      const response = JSON.stringify({
        usage: {
          input_tokens: 1000,
          input_tokens_details: {
            cached_tokens: 300,
            cache_write_tokens: -1,
          },
        },
      });

      const result = parseUsageFromResponseText(response, "openai-compatible");

      expect(result.usageMetrics?.input_tokens).toBe(700);
      expect(result.usageMetrics?.cache_creation_input_tokens).toBeUndefined();
    });

    it("should clamp ordinary input at zero when cache buckets exceed total input", () => {
      const response = JSON.stringify({
        usage: {
          input_tokens: 100,
          input_tokens_details: {
            cached_tokens: 80,
            cache_write_tokens: 50,
          },
        },
      });

      const result = parseUsageFromResponseText(response, "codex");

      expect(result.usageMetrics?.input_tokens).toBe(0);
      expect(result.usageMetrics?.cache_creation_input_tokens).toBe(50);
      expect(result.usageMetrics?.cache_read_input_tokens).toBe(80);
    });

    it("should subtract cached_tokens from input_tokens in SSE final usage chunk", () => {
      const sse = [
        'data: {"id":"chatcmpl-2","object":"chat.completion.chunk","created":1234567890,"model":"gpt-4","choices":[{"index":0,"delta":{"role":"assistant","content":"Hi"}}]}',
        "",
        'data: {"id":"chatcmpl-2","object":"chat.completion.chunk","created":1234567890,"model":"gpt-4","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":2006,"completion_tokens":300,"total_tokens":2306,"prompt_tokens_details":{"cached_tokens":1920}}}',
        "",
        "data: [DONE]",
      ].join("\n");

      const result = parseUsageFromResponseText(sse, "openai-compatible");

      expect(result.usageMetrics).not.toBeNull();
      expect(result.usageMetrics?.input_tokens).toBe(86);
      expect(result.usageMetrics?.cache_read_input_tokens).toBe(1920);
      expect(result.usageMetrics?.output_tokens).toBe(300);
    });

    it("should clamp input_tokens at zero when cached_tokens exceed prompt_tokens", () => {
      const response = JSON.stringify({
        usage: {
          prompt_tokens: 1500,
          completion_tokens: 100,
          prompt_tokens_details: {
            cached_tokens: 2000,
          },
        },
      });

      const result = parseUsageFromResponseText(response, "openai-compatible");

      expect(result.usageMetrics?.input_tokens).toBe(0);
      expect(result.usageMetrics?.cache_read_input_tokens).toBe(2000);
      expect(result.usageMetrics?.output_tokens).toBe(100);
    });

    it("should leave Claude usage with disjoint cache_read_input_tokens unchanged", () => {
      const response = JSON.stringify({
        usage: {
          input_tokens: 700,
          output_tokens: 200,
          cache_read_input_tokens: 300,
        },
      });

      const result = parseUsageFromResponseText(response, "claude");

      expect(result.usageMetrics?.input_tokens).toBe(700);
      expect(result.usageMetrics?.cache_read_input_tokens).toBe(300);
      expect(result.usageMetrics?.output_tokens).toBe(200);
    });
  });
});
