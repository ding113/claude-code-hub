import { randomUUID } from "node:crypto";
import { eq } from "drizzle-orm";
import { afterAll, describe, expect, test } from "vitest";
import { db, runWithDataDbScope } from "@/drizzle/db";
import { messageRequest, usageLedger } from "@/drizzle/schema";
import { insertRequest } from "@/repository/_shared/insert-request";

describe.skipIf(!process.env.DSN)("routing request inserts on PostgreSQL", () => {
  const key = `routing-${randomUUID()}`;
  const row = (index: number) => ({
    key,
    providerId: index + 10000,
    userId: index + 20000,
    model: "routing-batch",
    sessionId: "same-session",
    requestSequence: 1,
    costMultiplier: "1.45",
    affinityFingerprintChain: ["abc", "def"],
  });
  afterAll(async () => {
    await db.delete(messageRequest).where(eq(messageRequest.key, key));
    await db.delete(usageLedger).where(eq(usageLedger.key, key));
  });
  test("mixed users and duplicate requests get distinct committed rows and ledger IDs", async () => {
    const input = Array.from({ length: 51 }, (_, i) => row(i % 29));
    const saved = await runWithDataDbScope(() => Promise.all(input.map(insertRequest)));
    expect(new Set(saved.map((r) => r.id)).size).toBe(input.length);
    const ledger = await db.select().from(usageLedger).where(eq(usageLedger.key, key));
    const byId = new Map(ledger.map((r) => [r.requestId, r]));
    for (const [index, result] of saved.entries()) {
      const { userId, providerId, model, sessionId, affinityFingerprintChain } = input[index];
      expect(result).toMatchObject({
        userId,
        providerId,
        model,
        sessionId,
        affinityFingerprintChain,
      });
      expect(result.createdAt).toBeInstanceOf(Date);
      expect(byId.get(result.id)).toMatchObject({ userId, providerId, model, sessionId });
    }
  });
  test("one overlong model rolls back the statement, then only the bad row fails", async () => {
    const input = [row(201), { ...row(202), model: "x".repeat(129) }, row(203)];
    const results = await runWithDataDbScope(() => Promise.allSettled(input.map(insertRequest)));
    expect(results.map((r) => r.status)).toEqual(["fulfilled", "rejected", "fulfilled"]);
    const rows = await db.select().from(messageRequest).where(eq(messageRequest.key, key));
    expect(
      rows
        .filter((r) => r.providerId >= 10201)
        .map((r) => r.providerId)
        .sort()
    ).toEqual([10201, 10203]);
  });
});
