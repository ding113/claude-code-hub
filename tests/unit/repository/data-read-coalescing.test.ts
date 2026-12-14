import { setImmediate } from "node:timers/promises";
import { beforeEach, describe, expect, test, vi } from "vitest";
import { DbPoolAdmissionError } from "@/drizzle/admitted-client";
import { inDataDbScope, runWithDataDbScope } from "@/drizzle/db-scope";
import { coalesceDataReads } from "@/repository/_shared/coalesce-read";
import { findLatestPriceByModel } from "@/repository/model-price";
import { findEnabledProviderEndpointsByVendorAndType } from "@/repository/provider-endpoints";
import {
  getGroupCostMultiplier,
  invalidateGroupMultiplierCache,
} from "@/repository/provider-groups";
import { getSystemSettings } from "@/repository/system-config";

const db = vi.hoisted(() => ({ select: vi.fn(), execute: vi.fn() }));

vi.mock("@/drizzle/db", () => ({ db }));
vi.mock("@/lib/endpoint-circuit-breaker", () => ({ resetEndpointCircuit: vi.fn() }));
vi.mock("@/lib/redis/pubsub", () => ({
  CHANNEL_PROVIDER_GROUPS_UPDATED: "groups",
  publishCacheInvalidation: vi.fn(),
  subscribeCacheInvalidation: vi.fn(),
}));
vi.mock("@/lib/logger", () => ({
  logger: { debug: vi.fn(), info: vi.fn(), warn: vi.fn(), error: vi.fn() },
}));

// A Drizzle select is thenable both before and after orderBy/limit.
function query(rows: unknown[] | Promise<unknown[]>) {
  const result = Promise.resolve(rows);
  const chain = Object.assign(result, {
    from: () => chain,
    where: () => chain,
    orderBy: () => chain,
    limit: () => chain,
  });
  return chain;
}

describe("data-plane reads", () => {
  beforeEach(() => {
    invalidateGroupMultiplierCache();
  });

  test("collapses a burst of settings reads and keeps live results separate", async () => {
    db.select
      .mockReturnValueOnce(query([{ id: 1, billingModelSource: "original" }]))
      .mockReturnValueOnce(query([{ id: 1, billingModelSource: "redirected" }]));
    const batch = await Promise.all(
      Array.from({ length: 256 }, () => runWithDataDbScope(getSystemSettings))
    );

    expect(db.select).toHaveBeenCalledTimes(1);
    expect(batch.every((settings) => settings.billingModelSource === "original")).toBe(true);
    expect(batch[0].responseFixerConfig).not.toBe(batch[1].responseFixerConfig);
    expect(batch[1].createdAt).toBeInstanceOf(Date);
    expect((await runWithDataDbScope(getSystemSettings)).billingModelSource).toBe("redirected");
    expect(db.select).toHaveBeenCalledTimes(2);
  });

  test("shares exact and alias lookups without retaining misses or stale prices", async () => {
    const model = "vendor/test";
    const row = { modelName: "test", priceData: { input_cost_per_token: 0.25 } };
    db.select.mockImplementation(() => query([]));
    db.execute.mockResolvedValueOnce([]).mockResolvedValueOnce([row]);
    const read = () => runWithDataDbScope(() => findLatestPriceByModel(model));
    expect(await Promise.all([read(), read()])).toEqual([null, null]);
    const [a, b] = await Promise.all([read(), read()]);
    expect(db.select).toHaveBeenCalledTimes(2);
    expect(db.execute).toHaveBeenCalledTimes(2);
    expect(a?.priceData.input_cost_per_token).toBe(0.25);
    expect(a?.priceData).not.toBe(b?.priceData);

    // A new exact entry takes precedence over the previous alias immediately.
    db.select.mockReturnValueOnce(query([{ ...row, modelName: model, source: "manual" }]));
    expect(await read()).toMatchObject({ modelName: model, source: "manual" });
    expect(db.execute).toHaveBeenCalledTimes(2);
  });

  test("propagates nested admission errors to every reader and retries the next read", async () => {
    const error = new Error("query failed", { cause: new DbPoolAdmissionError("data", 56) });
    db.select
      .mockReturnValueOnce(query([]))
      .mockReturnValueOnce(
        query([{ modelName: "test", priceData: { input_cost_per_request: 1 } }])
      );
    db.execute.mockRejectedValueOnce(error);
    const read = () => runWithDataDbScope(() => findLatestPriceByModel("test"));
    const results = await Promise.allSettled([read(), read()]);
    expect(results).toEqual(Array(2).fill({ status: "rejected", reason: error }));
    expect(await read()).toMatchObject({ priceData: { input_cost_per_request: 1 } });
    expect(db.select).toHaveBeenCalledTimes(2);
  });

  test("refreshes a busy price key once after the previous query finishes", async () => {
    const old = Promise.withResolvers<unknown[]>();
    db.select
      .mockReturnValueOnce(query(old.promise))
      .mockReturnValueOnce(
        query([{ modelName: "test", priceData: { input_cost_per_token: 0.9 } }])
      );
    const read = () => runWithDataDbScope(() => findLatestPriceByModel("test"));
    const before = read();
    await setImmediate();
    const later = Promise.all(Array.from({ length: 256 }, read));
    await setImmediate();
    expect(db.select).toHaveBeenCalledTimes(1);
    old.resolve([{ modelName: "test", priceData: { input_cost_per_token: 0.1 } }]);
    expect((await before)?.priceData.input_cost_per_token).toBe(0.1);
    expect((await later).every((p) => p?.priceData.input_cost_per_token === 0.9)).toBe(true);
    expect(db.select).toHaveBeenCalledTimes(2);
  });

  test("a failed price read cannot poison its successor", async () => {
    const old = Promise.withResolvers<unknown[]>();
    db.select
      .mockReturnValueOnce(query(old.promise))
      .mockReturnValueOnce(
        query([{ modelName: "test", priceData: { input_cost_per_token: 0.42 } }])
      );
    const read = () => runWithDataDbScope(() => findLatestPriceByModel("test"));
    const before = read();
    await setImmediate();
    const later = read();
    old.reject(new DbPoolAdmissionError("data", 120));
    await expect(before).rejects.toBeInstanceOf(DbPoolAdmissionError);
    expect((await later)?.priceData.input_cost_per_token).toBe(0.42);
  });

  test("never joins a dispatched query after an endpoint was disabled", async () => {
    const old = Promise.withResolvers<unknown[]>();
    db.select.mockReturnValueOnce(query(old.promise)).mockReturnValueOnce(query([]));
    const read = () =>
      runWithDataDbScope(() => findEnabledProviderEndpointsByVendorAndType(1, "claude"));
    const before = read();
    await setImmediate();
    expect(db.select).toHaveBeenCalledTimes(1);

    const after = await read();
    expect(after).toEqual([]);
    old.resolve([{ id: 11, isEnabled: true }]);
    expect(await before).toMatchObject([{ id: 11 }]);
    expect(db.select).toHaveBeenCalledTimes(2);
  });

  test("keeps endpoint keys and returned lists independent", async () => {
    db.select
      .mockReturnValueOnce(query([{ id: 11 }]))
      .mockReturnValueOnce(query([{ id: 12 }]))
      .mockReturnValueOnce(query([{ id: 13 }]));
    const [a, b, c, d] = await runWithDataDbScope(() =>
      Promise.all([
        findEnabledProviderEndpointsByVendorAndType(1, "claude"),
        findEnabledProviderEndpointsByVendorAndType(1, "claude"),
        findEnabledProviderEndpointsByVendorAndType(1, "codex"),
        findEnabledProviderEndpointsByVendorAndType(2, "claude"),
      ])
    );

    a[0].id = 0;
    expect([b[0].id, c[0].id, d[0].id]).toEqual([11, 12, 13]);
    expect(db.select).toHaveBeenCalledTimes(3);
  });

  test("preserves group order, skips caching misses and honors invalidation", async () => {
    const groups = [
      { name: "paid", costMultiplier: "3" },
      { name: "other", costMultiplier: "4" },
    ];
    db.select.mockReturnValueOnce(query([])).mockImplementation(() => query(groups));
    const read = () => runWithDataDbScope(() => getGroupCostMultiplier("paid,other"));

    expect(await Promise.all([read(), read()])).toEqual([1, 1]);
    expect(await Promise.all([read(), read()])).toEqual([3, 3]);
    expect(await read()).toBe(3);
    expect(db.select).toHaveBeenCalledTimes(2);

    invalidateGroupMultiplierCache();
    expect(await runWithDataDbScope(() => getGroupCostMultiplier("other,paid"))).toBe(4);
    expect(await read()).toBe(3);
    expect(db.select).toHaveBeenCalledTimes(4);
  });

  test("never shares pool errors with control requests", async () => {
    const read = coalesceDataReads(
      async () => {
        if (inDataDbScope()) throw new DbPoolAdmissionError("data", 56);
        return "control";
      },
      () => "settings"
    );
    const data = runWithDataDbScope(read);
    await expect(read()).resolves.toBe("control");
    await expect(data).rejects.toBeInstanceOf(DbPoolAdmissionError);
  });

  test("falls through to normal reads when the number of distinct keys is large", async () => {
    const load = vi.fn(async (key: string) => key);
    const read = coalesceDataReads(load, (key) => key);
    const keys = Array.from({ length: 1024 }, (_, id) => String(id));
    const burst = runWithDataDbScope(() => Promise.all(keys.map(read)));
    expect(load).toHaveBeenCalledTimes(1024 - 256);
    expect(await burst).toEqual(keys);
  });
});
