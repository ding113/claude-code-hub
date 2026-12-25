import { describe, expect, test, vi } from "vitest";

function sqlText(statement: unknown): string {
  const chunks = (statement as { queryChunks?: unknown[] })?.queryChunks ?? [];
  return chunks
    .map((chunk) => {
      const value = (chunk as { value?: unknown })?.value;
      return Array.isArray(value) ? value.join("") : String(chunk);
    })
    .join("");
}

function createSelectQuery(rows: unknown[]) {
  const query: any = Promise.resolve(rows);
  query.from = vi.fn(() => query);
  query.orderBy = vi.fn(() => query);
  query.limit = vi.fn(() => query);
  return query;
}

describe("updateSystemSettings 事务内缺列降级", () => {
  test("在事务内用 savepoint 回滚失败的 UPDATE 后再执行降级重试", async () => {
    vi.resetModules();

    const now = new Date("2026-01-04T00:00:00.000Z");
    vi.useFakeTimers();
    vi.setSystemTime(now);

    const selectMock = vi.fn(() =>
      createSelectQuery([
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
    const dbUpdateMock = vi.fn();
    vi.doMock("@/drizzle/db", () => ({
      db: {
        select: selectMock,
        update: dbUpdateMock,
        insert: vi.fn(),
        execute: vi.fn(async () => ({ count: 0 })),
      },
    }));

    const statements: string[] = [];
    let txAborted = false;
    const executeMock = vi.fn(async (statement: unknown) => {
      const text = sqlText(statement);
      statements.push(text);
      if (text.startsWith("ROLLBACK TO SAVEPOINT")) txAborted = false;
    });

    let updateCalls = 0;
    const updateMock = vi.fn(() => {
      updateCalls += 1;
      const call = updateCalls;
      const query: Record<string, unknown> = {};
      query.set = vi.fn(() => query);
      query.where = vi.fn(() => query);
      query.returning = vi.fn(() => {
        if (txAborted) return Promise.reject({ code: "25P02" });
        if (call === 1) {
          txAborted = true;
          return Promise.reject({ code: "42703" });
        }
        return Promise.resolve([
          {
            id: 1,
            siteTitle: "Tx Updated",
            allowGlobalUsageView: false,
            currencyDisplay: "USD",
            billingModelSource: "original",
            createdAt: now,
            updatedAt: now,
          },
        ]);
      });
      return query;
    });

    const tx = { update: updateMock, execute: executeMock };
    const { updateSystemSettings } = await import("@/repository/system-config");

    const result = await updateSystemSettings({ siteTitle: "Tx Updated" }, tx as never);

    expect(result.siteTitle).toBe("Tx Updated");
    expect(updateMock).toHaveBeenCalledTimes(2);
    expect(statements).toEqual([
      "SAVEPOINT cch_system_settings_update",
      "ROLLBACK TO SAVEPOINT cch_system_settings_update",
      "RELEASE SAVEPOINT cch_system_settings_update",
      "SAVEPOINT cch_system_settings_update",
      "RELEASE SAVEPOINT cch_system_settings_update",
    ]);
    expect(dbUpdateMock).not.toHaveBeenCalled();

    vi.useRealTimers();
  });
});
