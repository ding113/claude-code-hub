import "server-only";

import { setImmediate } from "node:timers/promises";
import { inDataDbScope } from "@/drizzle/db-scope";

// Bound the per-turn map even when a burst contains entirely distinct model names.
const MAX_PENDING_KEYS = 256;

/**
 * Share identical data-plane reads arriving in one I/O turn. Detach the batch
 * BEFORE issuing SQL. A request arriving after a commit must never join a read
 * that could already have observed the pre-commit snapshot, even across workers.
 * Use only for reads whose entire input is in the key, never for auth or writes.
 */
export function coalesceDataReads<Args extends unknown[], Result>(
  read: (...args: Args) => Promise<Result>,
  keyFor: (...args: Args) => string,
  serialize = false
): (...args: Args) => Promise<Result> {
  const pending = new Map<string, Promise<Result>>();
  // Under sustained load, keep at most one price query in flight per model.
  // Later requests share the NEXT read, never the active read's snapshot.
  const active = new Map<string, Promise<Result>>();
  return async (...args) => {
    // Control-plane and transactional callers must retain their own pool and errors.
    if (!inDataDbScope()) return read(...args);

    const key = keyFor(...args);
    const existing = pending.get(key);
    if (existing) {
      const value = await existing;
      return value !== null && typeof value === "object" ? structuredClone(value) : value;
    }
    if (pending.size + active.size >= MAX_PENDING_KEYS) return read(...args);

    const batch = (active.get(key)?.catch(() => undefined) ?? setImmediate()).then(async () => {
      pending.delete(key);
      if (!serialize) return read(...args);
      const current = read(...args);
      active.set(key, current);
      try {
        return await current;
      } finally {
        active.delete(key);
      }
    });
    pending.set(key, batch);
    return batch;
  };
}
