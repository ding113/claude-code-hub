import "server-only";

import { asc, eq, inArray, isNull, sql } from "drizzle-orm";
import { db } from "@/drizzle/db";
import { providerGroups, providers } from "@/drizzle/schema";
import {
  getGroupMultiplierCacheVersion,
  invalidateGroupMultiplierCache,
  publishGroupMultiplierCacheInvalidation,
  readCachedGroupMultiplier,
  startGroupMultiplierCacheSubscription,
  writeCachedGroupMultiplier,
} from "@/lib/cache/provider-group-multiplier-cache";
import { PROVIDER_GROUP } from "@/lib/constants/provider.constants";
import { parseProviderGroups } from "@/lib/utils/provider-group";
import type {
  CreateProviderGroupInput,
  ProviderGroup,
  UpdateProviderGroupInput,
} from "@/types/provider-group";
import { coalesceDataReads } from "./_shared/coalesce-read";

// ---------------------------------------------------------------------------
// Internal: drizzle row -> ProviderGroup type transformer
// ---------------------------------------------------------------------------

type ProviderGroupRow = typeof providerGroups.$inferSelect;
type TransactionExecutor = Parameters<Parameters<typeof db.transaction>[0]>[0];
type ProviderGroupQueryExecutor = Pick<TransactionExecutor, "select">;
type ProviderGroupMutationExecutor = Pick<TransactionExecutor, "update">;

function toProviderGroup(row: ProviderGroupRow): ProviderGroup {
  return {
    id: row.id,
    name: row.name,
    costMultiplier: Number(row.costMultiplier),
    description: row.description ?? null,
    createdAt: row.createdAt!,
    updatedAt: row.updatedAt!,
  };
}

export { invalidateGroupMultiplierCache };

// ---------------------------------------------------------------------------
// Query functions
// ---------------------------------------------------------------------------

/**
 * Return all provider groups sorted by name, with "default" always first.
 */
export async function findAllProviderGroups(): Promise<ProviderGroup[]> {
  const rows = await db
    .select()
    .from(providerGroups)
    .orderBy(
      sql`CASE WHEN ${providerGroups.name} = ${PROVIDER_GROUP.DEFAULT} THEN 0 ELSE 1 END`,
      asc(providerGroups.name)
    );

  return rows.map(toProviderGroup);
}

/**
 * Look up a single provider group by its unique name.
 */
export async function findProviderGroupByName(name: string): Promise<ProviderGroup | null> {
  const [row] = await db
    .select()
    .from(providerGroups)
    .where(eq(providerGroups.name, name))
    .limit(1);

  return row ? toProviderGroup(row) : null;
}

/**
 * Look up a single provider group by its id.
 */
export async function findProviderGroupById(
  id: number,
  executor: ProviderGroupQueryExecutor = db
): Promise<ProviderGroup | null> {
  const [row] = await executor
    .select()
    .from(providerGroups)
    .where(eq(providerGroups.id, id))
    .limit(1);

  return row ? toProviderGroup(row) : null;
}

// ---------------------------------------------------------------------------
// Mutation functions
// ---------------------------------------------------------------------------

/**
 * Create a new provider group.
 */
export async function createProviderGroup(input: CreateProviderGroupInput): Promise<ProviderGroup> {
  const [row] = await db
    .insert(providerGroups)
    .values({
      name: input.name,
      costMultiplier: input.costMultiplier?.toString() ?? "1.0",
      description: input.description ?? null,
    })
    .returning();

  return toProviderGroup(row);
}

/**
 * Update an existing provider group by id.
 * Returns null if the row does not exist.
 */
export async function updateProviderGroup(
  id: number,
  input: UpdateProviderGroupInput,
  executor: ProviderGroupMutationExecutor = db
): Promise<ProviderGroup | null> {
  const setData: Record<string, unknown> = {
    updatedAt: new Date(),
  };

  if (input.costMultiplier !== undefined) {
    setData.costMultiplier = input.costMultiplier.toString();
  }
  if (input.description !== undefined) {
    setData.description = input.description;
  }

  const [row] = await executor
    .update(providerGroups)
    .set(setData)
    .where(eq(providerGroups.id, id))
    .returning();

  if (!row) return null;

  return toProviderGroup(row);
}

/**
 * Count how many providers reference the given group name in their groupTag.
 * Used to prevent orphaning providers when a group is deleted.
 *
 * Note: `groupTag` is a comma/newline separated string, so we parse each
 * provider's tag and count matches. Provider count is small, no optimization
 * needed.
 */
export async function countProvidersUsingGroup(name: string): Promise<number> {
  const rows = await db
    .select({ groupTag: providers.groupTag })
    .from(providers)
    .where(isNull(providers.deletedAt));

  let count = 0;
  for (const row of rows) {
    const groups = parseProviderGroups(row.groupTag);
    if (groups.includes(name)) {
      count++;
    }
  }
  return count;
}

/**
 * 批量确保给定分组名在 provider_groups 表中存在。
 *
 * 用于 source-of-truth (providers.groupTag 字符串) 向元数据侧表的写时同步。
 * 对每个不存在的分组名插入一行（使用 schema 默认倍率 1.0，description 为 null），
 * 已存在的名字走 ON CONFLICT DO NOTHING 忽略，保证幂等与并发安全。
 *
 * 不触发 audit——这是系统级同步，非用户显式操作。
 */
export async function ensureProviderGroupsExist(names: string[]): Promise<void> {
  const unique = Array.from(new Set(names.map((n) => n.trim()).filter((n) => n.length > 0)));
  if (unique.length === 0) return;

  await db
    .insert(providerGroups)
    .values(unique.map((name) => ({ name })))
    .onConflictDoNothing({ target: providerGroups.name });

  await publishGroupMultiplierCacheInvalidation();
}

/**
 * Delete a provider group by id.
 * Throws an error when attempting to delete the "default" group.
 */
export async function deleteProviderGroup(id: number): Promise<void> {
  // Look up the group to check its name before deleting.
  const [existing] = await db
    .select({ name: providerGroups.name })
    .from(providerGroups)
    .where(eq(providerGroups.id, id))
    .limit(1);

  if (existing?.name === PROVIDER_GROUP.DEFAULT) {
    throw new Error("Cannot delete the default provider group");
  }

  await db.delete(providerGroups).where(eq(providerGroups.id, id));
}

// ---------------------------------------------------------------------------
// Hot-path helper (cached)
// ---------------------------------------------------------------------------

const readGroupMultiplier = coalesceDataReads(loadGroupMultiplier, (groups) => groups);

/**
 * Return the cost multiplier for an effective provider group string.
 *
 * The input can be a single group name ("premium") or a comma/newline
 * separated list as stored on users / keys ("premium,enterprise").
 *
 * Resolution policy: the first group in the parsed list that exists in the
 * provider_groups table wins. This gives users and admins a predictable
 * ordering (the user's first-declared group takes precedence).
 *
 * Falls back to 1.0 when none of the groups exist.
 *
 * Results are cached in-memory with a 60-second TTL and a 10,000-entry bound
 * so that the proxy pipeline can call this on every request without unbounded
 * memory growth or extra DB round-trips.
 * Cache misses (value === 1.0 because no matching row was found) are NOT
 * cached, so newly-created groups propagate on the next request.
 *
 * 每个进程通过 Redis Pub/Sub 接收失效通知。订阅暂时不可用时自动退化到 TTL；
 * 版本号可防止失效事件之后才返回的旧查询结果重新污染缓存。
 */
export async function getGroupCostMultiplier(rawGroupString: string): Promise<number> {
  // 已有缓存的进程必须同时拥有失效订阅。初始化不阻塞热路径；多核心启动器会在
  // worker ready 前主动等待首次订阅，外部多实例部署则在首次请求时懒启动。
  startGroupMultiplierCacheSubscription();

  // Cache hit fast-path: we key the cache on the raw input string so that
  // repeated lookups for the same user bypass parsing + DB entirely.
  const cached = readCachedGroupMultiplier(rawGroupString);
  if (cached !== undefined) return cached;

  return readGroupMultiplier(rawGroupString);
}

async function loadGroupMultiplier(rawGroupString: string): Promise<number> {
  const parsedGroups = parseProviderGroups(rawGroupString);
  if (parsedGroups.length === 0) {
    return 1.0;
  }

  const cacheVersion = getGroupMultiplierCacheVersion();
  const rows = await db
    .select({
      name: providerGroups.name,
      costMultiplier: providerGroups.costMultiplier,
    })
    .from(providerGroups)
    .where(inArray(providerGroups.name, parsedGroups));

  const multiplierByName = new Map(rows.map((row) => [row.name, Number(row.costMultiplier)]));

  let resolved: number | null = null;
  for (const name of parsedGroups) {
    const multiplier = multiplierByName.get(name);
    if (multiplier !== undefined) {
      resolved = multiplier;
      break;
    }
  }

  // Only cache real hits. Caching misses would defer new-group visibility by
  // up to CACHE_TTL_MS on this process and is rarely worth the win.
  if (resolved !== null) {
    writeCachedGroupMultiplier(rawGroupString, resolved, cacheVersion);
    return resolved;
  }

  return 1.0;
}
