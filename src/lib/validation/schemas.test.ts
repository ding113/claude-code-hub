import { describe, expect, test } from "vitest";

import {
  NEW_API_ACCESS_TOKEN_MAX_LENGTH,
  NEW_API_USER_ID_MAX,
  PROVIDER_KEY_MAX_LENGTH,
} from "@/lib/constants/provider.constants";
import {
  CreateProviderSchema,
  CreateUserSchema,
  UpdateProviderSchema,
  UpdateUserSchema,
} from "./schemas";

describe("Provider schemas - priority/weight/costMultiplier 规则对齐", () => {
  describe("UpdateProviderSchema", () => {
    test("priority 接受 0 和正整数，拒绝负数", () => {
      expect(UpdateProviderSchema.safeParse({ priority: -100 }).success).toBe(false);
      expect(UpdateProviderSchema.safeParse({ priority: -1 }).success).toBe(false);
      expect(UpdateProviderSchema.safeParse({ priority: 0 }).success).toBe(true);
      expect(UpdateProviderSchema.safeParse({ priority: 123 }).success).toBe(true);
    });

    test("weight 接受 1-100 正整数，拒绝 0 和超出范围的值", () => {
      expect(UpdateProviderSchema.safeParse({ weight: 0 }).success).toBe(false);
      expect(UpdateProviderSchema.safeParse({ weight: 1 }).success).toBe(true);
      expect(UpdateProviderSchema.safeParse({ weight: 100 }).success).toBe(true);
      expect(UpdateProviderSchema.safeParse({ weight: 101 }).success).toBe(false);
      expect(UpdateProviderSchema.safeParse({ weight: -1 }).success).toBe(false);
    });

    test("costMultiplier 接受 0 和正数（含小数），使用 coerce 支持字符串转换", () => {
      expect(UpdateProviderSchema.safeParse({ cost_multiplier: 0 }).success).toBe(true);
      expect(UpdateProviderSchema.safeParse({ cost_multiplier: 0.5 }).success).toBe(true);
      expect(UpdateProviderSchema.safeParse({ cost_multiplier: 1.5 }).success).toBe(true);
      // coerce 会将字符串转为数字
      expect(UpdateProviderSchema.safeParse({ cost_multiplier: "0.5" }).success).toBe(true);
      expect(UpdateProviderSchema.safeParse({ cost_multiplier: "1.5" }).success).toBe(true);
      // 负数被拒绝
      expect(UpdateProviderSchema.safeParse({ cost_multiplier: -1 }).success).toBe(false);
    });

    test("非法值被拒绝", () => {
      // priority: 字符串和 null 被拒绝
      expect(UpdateProviderSchema.safeParse({ priority: "-100" }).success).toBe(false);
      expect(UpdateProviderSchema.safeParse({ priority: "abc" }).success).toBe(false);
      expect(UpdateProviderSchema.safeParse({ priority: null }).success).toBe(false);

      // weight: 字符串和 null 被拒绝
      expect(UpdateProviderSchema.safeParse({ weight: "0" }).success).toBe(false);
      expect(UpdateProviderSchema.safeParse({ weight: null }).success).toBe(false);

      // cost_multiplier: 非数字字符串被拒绝
      expect(UpdateProviderSchema.safeParse({ cost_multiplier: "abc" }).success).toBe(false);
      // 注意: null 会被 coerce 转为 0 (Number(null) === 0)，所以会通过
    });
  });

  describe("CreateProviderSchema", () => {
    const base = {
      name: "测试供应商",
      url: "https://api.example.com",
      key: "sk-test",
    };

    test("priority 接受 0 和正整数，拒绝负数", () => {
      expect(CreateProviderSchema.safeParse({ ...base, priority: -100 }).success).toBe(false);
      expect(CreateProviderSchema.safeParse({ ...base, priority: -1 }).success).toBe(false);
      expect(CreateProviderSchema.safeParse({ ...base, priority: 0 }).success).toBe(true);
      expect(CreateProviderSchema.safeParse({ ...base, priority: 123 }).success).toBe(true);
    });

    test("weight 接受 1-100 正整数，拒绝 0 和超出范围的值", () => {
      expect(CreateProviderSchema.safeParse({ ...base, weight: 0 }).success).toBe(false);
      expect(CreateProviderSchema.safeParse({ ...base, weight: 1 }).success).toBe(true);
      expect(CreateProviderSchema.safeParse({ ...base, weight: 100 }).success).toBe(true);
      expect(CreateProviderSchema.safeParse({ ...base, weight: 101 }).success).toBe(false);
      expect(CreateProviderSchema.safeParse({ ...base, weight: -1 }).success).toBe(false);
    });

    test("costMultiplier 接受 0 和正数（含小数），使用 coerce 支持字符串转换", () => {
      expect(CreateProviderSchema.safeParse({ ...base, cost_multiplier: 0 }).success).toBe(true);
      expect(CreateProviderSchema.safeParse({ ...base, cost_multiplier: 0.5 }).success).toBe(true);
      expect(CreateProviderSchema.safeParse({ ...base, cost_multiplier: 1.5 }).success).toBe(true);
      // coerce 会将字符串转为数字
      expect(CreateProviderSchema.safeParse({ ...base, cost_multiplier: "0.5" }).success).toBe(
        true
      );
      expect(CreateProviderSchema.safeParse({ ...base, cost_multiplier: "1.5" }).success).toBe(
        true
      );
      // 负数被拒绝
      expect(CreateProviderSchema.safeParse({ ...base, cost_multiplier: -1 }).success).toBe(false);
    });

    test("非法值被拒绝", () => {
      // priority: 字符串和 null 被拒绝
      expect(CreateProviderSchema.safeParse({ ...base, priority: "-100" }).success).toBe(false);
      expect(CreateProviderSchema.safeParse({ ...base, priority: "abc" }).success).toBe(false);
      expect(CreateProviderSchema.safeParse({ ...base, priority: null }).success).toBe(false);

      // weight: 字符串和 null 被拒绝
      expect(CreateProviderSchema.safeParse({ ...base, weight: "0" }).success).toBe(false);
      expect(CreateProviderSchema.safeParse({ ...base, weight: null }).success).toBe(false);

      // cost_multiplier: 非数字字符串被拒绝
      expect(CreateProviderSchema.safeParse({ ...base, cost_multiplier: "abc" }).success).toBe(
        false
      );
      // 注意: null 会被 coerce 转为 0 (Number(null) === 0)，所以会通过
    });

    test("allowed_clients/blocked_clients 支持 null 并归一化为空数组", () => {
      const base = {
        name: "测试供应商",
        url: "https://api.example.com",
        key: "sk-test",
      };

      const parsed = CreateProviderSchema.parse({
        ...base,
        allowed_clients: null,
        blocked_clients: null,
      });

      expect(parsed.allowed_clients).toEqual([]);
      expect(parsed.blocked_clients).toEqual([]);
    });
  });

  describe("client restrictions null normalization", () => {
    test("UpdateProviderSchema 将 null 归一化为空数组", () => {
      const parsed = UpdateProviderSchema.parse({
        allowed_clients: null,
        blocked_clients: null,
      });

      expect(parsed.allowed_clients).toEqual([]);
      expect(parsed.blocked_clients).toEqual([]);
    });

    test("CreateUserSchema 将 null 归一化为空数组", () => {
      const parsed = CreateUserSchema.parse({
        name: "test-user",
        allowedClients: null,
        blockedClients: null,
      });

      expect(parsed.allowedClients).toEqual([]);
      expect(parsed.blockedClients).toEqual([]);
    });

    test("UpdateUserSchema 将 null 归一化为空数组", () => {
      const parsed = UpdateUserSchema.parse({
        allowedClients: null,
        blockedClients: null,
      });

      expect(parsed.allowedClients).toEqual([]);
      expect(parsed.blockedClients).toEqual([]);
    });
  });
});

describe("Provider schemas - Codex reasoning effort", () => {
  const baseCreate = {
    name: "Codex max",
    url: "https://api.openai.com",
    key: "sk-test",
    provider_type: "codex" as const,
  };

  test.each(["max", "persistent"])("创建和更新供应商时接受 %s", (effort) => {
    expect(
      CreateProviderSchema.safeParse({
        ...baseCreate,
        codex_reasoning_effort_preference: effort,
      }).success
    ).toBe(true);
    expect(
      UpdateProviderSchema.safeParse({ codex_reasoning_effort_preference: effort }).success
    ).toBe(true);
  });

  test("ultra 是 Codex 产品模式，不是 Responses API reasoning.effort", () => {
    expect(
      CreateProviderSchema.safeParse({
        ...baseCreate,
        codex_reasoning_effort_preference: "ultra",
      }).success
    ).toBe(false);
    expect(
      UpdateProviderSchema.safeParse({ codex_reasoning_effort_preference: "ultra" }).success
    ).toBe(false);
  });
});

describe("Provider schemas - custom_headers", () => {
  const baseCreate = {
    name: "测试供应商",
    url: "https://api.example.com",
    key: "sk-test",
  };

  describe("CreateProviderSchema", () => {
    test("接受合法的 custom_headers 对象", () => {
      const parsed = CreateProviderSchema.parse({
        ...baseCreate,
        custom_headers: { "cf-aig-authorization": "Bearer test" },
      });
      expect(parsed.custom_headers).toEqual({ "cf-aig-authorization": "Bearer test" });
    });

    test("空对象归一化为 null", () => {
      const parsed = CreateProviderSchema.parse({
        ...baseCreate,
        custom_headers: {},
      });
      expect(parsed.custom_headers).toBeNull();
    });

    test("显式 null 保留为 null", () => {
      const parsed = CreateProviderSchema.parse({
        ...baseCreate,
        custom_headers: null,
      });
      expect(parsed.custom_headers).toBeNull();
    });

    test("缺失字段不出现在输出中", () => {
      const parsed = CreateProviderSchema.parse(baseCreate);
      expect(parsed.custom_headers).toBeUndefined();
    });

    test("拒绝受保护的鉴权头 Authorization", () => {
      const result = CreateProviderSchema.safeParse({
        ...baseCreate,
        custom_headers: { Authorization: "Bearer x" },
      });
      expect(result.success).toBe(false);
    });

    test("拒绝受保护的 x-api-key", () => {
      const result = CreateProviderSchema.safeParse({
        ...baseCreate,
        custom_headers: { "x-api-key": "secret" },
      });
      expect(result.success).toBe(false);
    });

    test("拒绝受保护的 x-goog-api-key", () => {
      const result = CreateProviderSchema.safeParse({
        ...baseCreate,
        custom_headers: { "X-Goog-Api-Key": "secret" },
      });
      expect(result.success).toBe(false);
    });

    test("拒绝包含 CRLF 的值", () => {
      const result = CreateProviderSchema.safeParse({
        ...baseCreate,
        custom_headers: { "x-foo": "bar\r\nbad: header" },
      });
      expect(result.success).toBe(false);
    });

    test("拒绝非字符串值", () => {
      const result = CreateProviderSchema.safeParse({
        ...baseCreate,
        custom_headers: { "x-foo": 123 },
      });
      expect(result.success).toBe(false);
    });

    test("拒绝 JSON 数组", () => {
      const result = CreateProviderSchema.safeParse({
        ...baseCreate,
        custom_headers: ["bad"],
      });
      expect(result.success).toBe(false);
    });

    test("拒绝大小写不同的重复 header 名", () => {
      const result = CreateProviderSchema.safeParse({
        ...baseCreate,
        custom_headers: { "X-Foo": "1", "x-foo": "2" },
      });
      expect(result.success).toBe(false);
    });

    test("拒绝包含非法字符的 header 名", () => {
      const result = CreateProviderSchema.safeParse({
        ...baseCreate,
        custom_headers: { "x foo": "bar" },
      });
      expect(result.success).toBe(false);
    });
  });

  describe("UpdateProviderSchema", () => {
    test("接受合法的 custom_headers 对象", () => {
      const parsed = UpdateProviderSchema.parse({
        custom_headers: { "cf-aig-authorization": "Bearer test" },
      });
      expect(parsed.custom_headers).toEqual({ "cf-aig-authorization": "Bearer test" });
    });

    test("空对象归一化为 null", () => {
      const parsed = UpdateProviderSchema.parse({ custom_headers: {} });
      expect(parsed.custom_headers).toBeNull();
    });

    test("显式 null 保留为 null", () => {
      const parsed = UpdateProviderSchema.parse({ custom_headers: null });
      expect(parsed.custom_headers).toBeNull();
    });

    test("拒绝受保护的鉴权头", () => {
      expect(
        UpdateProviderSchema.safeParse({
          custom_headers: { authorization: "Bearer x" },
        }).success
      ).toBe(false);
    });

    test("拒绝 CRLF 注入", () => {
      expect(
        UpdateProviderSchema.safeParse({
          custom_headers: { "x-foo": "bad\nvalue" },
        }).success
      ).toBe(false);
    });
  });
});

describe("Provider schemas - API 密钥长度限制", () => {
  const createBase = {
    name: "测试供应商",
    url: "https://api.example.com",
  };

  test("CreateProviderSchema 接受远超旧 1024 限制的密钥", () => {
    const longKey = "k".repeat(8192);
    expect(CreateProviderSchema.safeParse({ ...createBase, key: longKey }).success).toBe(true);
  });

  test("CreateProviderSchema 接受长度正好为上限的密钥", () => {
    const maxKey = "k".repeat(PROVIDER_KEY_MAX_LENGTH);
    expect(CreateProviderSchema.safeParse({ ...createBase, key: maxKey }).success).toBe(true);
  });

  test("CreateProviderSchema 拒绝超出上限的密钥", () => {
    const tooLongKey = "k".repeat(PROVIDER_KEY_MAX_LENGTH + 1);
    expect(CreateProviderSchema.safeParse({ ...createBase, key: tooLongKey }).success).toBe(false);
  });

  test("CreateProviderSchema 仍拒绝空密钥", () => {
    expect(CreateProviderSchema.safeParse({ ...createBase, key: "" }).success).toBe(false);
  });

  test("UpdateProviderSchema 接受远超旧 1024 限制的密钥", () => {
    const longKey = "k".repeat(65536);
    expect(UpdateProviderSchema.safeParse({ key: longKey }).success).toBe(true);
  });

  test("UpdateProviderSchema 接受长度正好为上限的密钥", () => {
    const maxKey = "k".repeat(PROVIDER_KEY_MAX_LENGTH);
    expect(UpdateProviderSchema.safeParse({ key: maxKey }).success).toBe(true);
  });

  test("UpdateProviderSchema 拒绝超出上限的密钥", () => {
    const tooLongKey = "k".repeat(PROVIDER_KEY_MAX_LENGTH + 1);
    expect(UpdateProviderSchema.safeParse({ key: tooLongKey }).success).toBe(false);
  });

  test("UpdateProviderSchema 仍拒绝空密钥", () => {
    expect(UpdateProviderSchema.safeParse({ key: "" }).success).toBe(false);
  });
});

describe("Provider schemas - New API 系统访问令牌与用户 ID", () => {
  const createBase = {
    name: "测试供应商",
    url: "https://api.example.com",
    key: "sk-test",
  };

  test("未提交时两个字段都保持缺省", () => {
    const parsed = CreateProviderSchema.parse(createBase);
    expect(parsed.new_api_access_token).toBeUndefined();
    expect(parsed.new_api_user_id).toBeUndefined();
  });

  test("令牌去掉两端空白后保存", () => {
    const parsed = CreateProviderSchema.parse({
      ...createBase,
      new_api_access_token: "  pat-token  ",
      new_api_user_id: 7,
    });
    expect(parsed.new_api_access_token).toBe("pat-token");
    expect(parsed.new_api_user_id).toBe(7);
  });

  test("空白令牌与 null 都表示清除", () => {
    expect(UpdateProviderSchema.parse({ new_api_access_token: "   " }).new_api_access_token).toBe(
      null
    );
    expect(UpdateProviderSchema.parse({ new_api_access_token: null }).new_api_access_token).toBe(
      null
    );
    expect(UpdateProviderSchema.parse({ new_api_user_id: null }).new_api_user_id).toBe(null);
  });

  test("拒绝超出长度上限的令牌", () => {
    const tooLong = "t".repeat(NEW_API_ACCESS_TOKEN_MAX_LENGTH + 1);
    expect(UpdateProviderSchema.safeParse({ new_api_access_token: tooLong }).success).toBe(false);
    expect(
      UpdateProviderSchema.safeParse({
        new_api_access_token: "t".repeat(NEW_API_ACCESS_TOKEN_MAX_LENGTH),
      }).success
    ).toBe(true);
  });

  test("用户 ID 必须是范围内的正整数", () => {
    for (const value of [0, -1, 1.5, NEW_API_USER_ID_MAX + 1, "7"]) {
      expect(UpdateProviderSchema.safeParse({ new_api_user_id: value }).success).toBe(false);
    }
    expect(UpdateProviderSchema.safeParse({ new_api_user_id: NEW_API_USER_ID_MAX }).success).toBe(
      true
    );
  });
});

describe("Provider schemas - custom_headers templates", () => {
  const baseCreate = {
    name: "测试供应商",
    url: "https://api.example.com",
    key: "sk-test",
    provider_type: "claude" as const,
  };

  test("CreateProviderSchema 接受动态模板值", () => {
    const parsed = CreateProviderSchema.parse({
      ...baseCreate,
      custom_headers: {
        "x-session-id": "{{session.id}}",
        "x-ua": "{{header.user-agent}}",
      },
    });
    expect(parsed.custom_headers).toEqual({
      "x-session-id": "{{session.id}}",
      "x-ua": "{{header.user-agent}}",
    });
  });

  test("CreateProviderSchema 拒绝未知模板", () => {
    const result = CreateProviderSchema.safeParse({
      ...baseCreate,
      custom_headers: { "x-foo": "{{foo}}" },
    });
    expect(result.success).toBe(false);
  });

  test("UpdateProviderSchema 接受动态模板值", () => {
    const parsed = UpdateProviderSchema.parse({
      custom_headers: { "x-client-session": "{{session.client_id}}" },
    });
    expect(parsed.custom_headers).toEqual({
      "x-client-session": "{{session.client_id}}",
    });
  });
});
