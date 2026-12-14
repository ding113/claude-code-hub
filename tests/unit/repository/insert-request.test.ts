// @vitest-environment node
import { beforeEach, describe, expect, test, vi } from "vitest";
import { DbPoolAdmissionError } from "@/drizzle/admitted-client";
import { runWithDataDbScope } from "@/drizzle/db-scope";
import { insertRequest } from "@/repository/_shared/insert-request";

const storage = vi.hoisted(() => ({ batch: vi.fn(), single: vi.fn() }));
vi.mock("@/drizzle/db", () => ({
  db: {
    $with: () => ({ as: () => ({}) }),
    select: () => ({ from: () => ({}) }),
    with: () => ({
      insert: () => ({ values: (rows: unknown[]) => ({ returning: () => storage.batch(rows) }) }),
    }),
    insert: () => ({ values: (row: unknown) => ({ returning: () => storage.single(row) }) }),
  },
}));
const row = (index: number) => ({
  key: `key-${index}`,
  userId: index,
  providerId: index + 100,
  model: "model",
});
const insert = (n: number) =>
  runWithDataDbScope(() =>
    Promise.allSettled(Array.from({ length: n }, (_, i) => insertRequest(row(i))))
  );
describe("request insert ownership", () => {
  beforeEach(() => {
    storage.single
      .mockReset()
      .mockImplementation(async (value) => [{ ...value, id: value.userId + 1 }]);
    storage.batch.mockReset().mockImplementation(async (values) =>
      values
        .map((item: ReturnType<typeof row>, position: number) => ({
          ...item,
          position,
          id: item.userId + 1,
        }))
        .reverse()
    );
  });

  test("uses an unbatched query for control and isolated data requests", async () => {
    await expect(insertRequest(row(2))).resolves.toMatchObject({ userId: 2, id: 3 });
    await expect(runWithDataDbScope(() => insertRequest(row(4)))).resolves.toMatchObject({
      userId: 4,
      id: 5,
    });
    expect(storage.batch).not.toHaveBeenCalled();
    expect(storage.single).toHaveBeenCalledTimes(2);
  });
  test("correlates shuffled results and splits bursts at 16", async () => {
    const results = await insert(33);
    for (const [i, result] of results.entries()) {
      expect(result).toEqual({ status: "fulfilled", value: { ...row(i), id: i + 1 } });
    }
    expect(storage.batch).toHaveBeenCalledTimes(2);
    expect(storage.single).toHaveBeenCalledOnce();
  });
  test.each([
    { name: "incomplete", result: [{ position: 0 }] },
    { name: "duplicate", result: [{ position: 0 }, { position: 0 }] },
    { name: "unknown", result: [{ position: 1 }, { position: 5 }] },
  ])("rejects $name results without publishing any rows", async ({ result }) => {
    storage.batch.mockResolvedValueOnce(result);
    expect((await insert(2)).every((r) => r.status === "rejected")).toBe(true);
    expect(storage.single).not.toHaveBeenCalled();
  });
  test("never retries a transaction of unknown outcome or exposes another tenant's SQL", async () => {
    storage.batch.mockRejectedValueOnce(new Error("query failed for key-1"));
    const results = await insert(3);
    expect(
      results.every(
        (r) => r.status === "rejected" && r.reason.message === "Could not store request batch"
      )
    ).toBe(true);
    expect(storage.batch).toHaveBeenCalledOnce();
    expect(storage.single).not.toHaveBeenCalled();
  });
  test("preserves the data pool overload signal", async () => {
    const error = new DbPoolAdmissionError("data", 42);
    storage.batch.mockRejectedValueOnce(new Error("query failed for key-1", { cause: error }));
    const results = await insert(2);
    for (const r of results) {
      expect(r).toMatchObject({
        status: "rejected",
        reason: { code: error.code, pool: "data", maxOutstanding: 42 },
      });
    }
  });
  test("isolates a single invalid row after a definite rollback", async () => {
    const error = Object.assign(new Error("failed query", { cause: { code: "22001" } }), {
      name: "DrizzleQueryError",
    });
    storage.batch.mockRejectedValueOnce(error);
    storage.single.mockRejectedValueOnce(error);
    const results = await insert(2);
    expect(results[0]).toMatchObject({ status: "rejected" });
    expect(results[1]).toMatchObject({ status: "fulfilled", value: { id: 2 } });
  });
});
