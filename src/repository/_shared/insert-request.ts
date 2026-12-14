import "server-only";

import { setImmediate } from "node:timers";
import { sql } from "drizzle-orm";
import { DbPoolAdmissionError, findSafeDatabaseError } from "@/drizzle/admitted-client";
import { db } from "@/drizzle/db";
import { inDataDbScope } from "@/drizzle/db-scope";
import { messageRequest } from "@/drizzle/schema";

const fields = {
  id: messageRequest.id,
  providerId: messageRequest.providerId,
  userId: messageRequest.userId,
  key: messageRequest.key,
  model: messageRequest.model,
  originalModel: messageRequest.originalModel, // 原始模型（重定向前）
  durationMs: messageRequest.durationMs,
  costUsd: messageRequest.costUsd,
  costMultiplier: messageRequest.costMultiplier, // 新增
  sessionId: messageRequest.sessionId, // 新增
  sessionIdentity: messageRequest.sessionIdentity,
  sessionIdentityKind: messageRequest.sessionIdentityKind,
  affinityScopeTag: messageRequest.affinityScopeTag,
  affinityFingerprint: messageRequest.affinityFingerprint,
  affinityFingerprintChain: messageRequest.affinityFingerprintChain,
  isReplay: messageRequest.isReplay,
  replaySourceRequestId: messageRequest.replaySourceRequestId,
  requestSequence: messageRequest.requestSequence, // Request Sequence
  routingTrace: messageRequest.routingTrace,
  userAgent: messageRequest.userAgent, // 新增
  clientIp: messageRequest.clientIp, // 客户端 IP
  endpoint: messageRequest.endpoint, // 新增：返回端点
  messagesCount: messageRequest.messagesCount, // 新增
  cacheTtlApplied: messageRequest.cacheTtlApplied,
  cacheCreationInputTokens: messageRequest.cacheCreationInputTokens,
  cacheCreation5mInputTokens: messageRequest.cacheCreation5mInputTokens,
  cacheCreation1hInputTokens: messageRequest.cacheCreation1hInputTokens,
  cacheReadInputTokens: messageRequest.cacheReadInputTokens,
  specialSettings: messageRequest.specialSettings,
  createdAt: messageRequest.createdAt,
  updatedAt: messageRequest.updatedAt,
  deletedAt: messageRequest.deletedAt,
};

type NewRequest = typeof messageRequest.$inferInsert;
type RequestRecord = Pick<typeof messageRequest.$inferSelect, keyof typeof fields>;
type Pending = {
  row: NewRequest;
  resolve: (value: RequestRecord) => void;
  reject: (error: unknown) => void;
};

// One turn only. Never wait for a batch to fill, or forward before the
// database has committed the request and returned its real serial ID.
const BATCH_SIZE = 16;
let pending: Pending[] | null = null;

export async function insertRequest(row: NewRequest): Promise<RequestRecord> {
  if (!inDataDbScope()) return insertOne(row);
  return new Promise((resolve, reject) => {
    if (!pending) {
      const batch: Pending[] = [];
      pending = batch;
      setImmediate(() => {
        if (pending === batch) pending = null;
        void flush(batch);
      });
    }
    pending.push({ row, resolve, reject });
    if (pending.length === BATCH_SIZE) pending = null;
  });
}

async function insertOne(row: NewRequest): Promise<RequestRecord> {
  const [saved] = await db.insert(messageRequest).values(row).returning(fields);
  return saved;
}

async function flush(batch: Pending[]): Promise<void> {
  if (batch.length === 1) {
    const item = batch[0];
    await insertOne(item.row).then(item.resolve, item.reject);
    return;
  }
  try {
    // RETURNING has no ordering guarantee. Allocate the same sequence the
    // column uses and correlate on ID, even for identical requests.
    const assigned = db.$with("assigned").as(
      db
        .select({
          pos: sql<number>`pos`.as("pos"),
          rid: sql<number>`nextval(pg_get_serial_sequence('message_request', 'id'))::integer`.as(
            "rid"
          ),
        })
        .from(sql`generate_series(0, ${batch.length}::integer - 1) AS positions(pos)`)
    );
    const saved = await db
      .with(assigned)
      .insert(messageRequest)
      .values(
        batch.map(({ row }, pos) => ({
          ...row,
          id: sql<number>`(SELECT rid FROM assigned WHERE assigned.pos = ${pos}::integer)`,
        }))
      )
      .returning({
        ...fields,
        position: sql<number>`(SELECT pos FROM assigned WHERE assigned.rid = message_request.id)`,
      });
    const rows: RequestRecord[] = new Array(batch.length);
    if (saved.length !== batch.length) throw new Error("Incomplete request insert");
    for (const { position, ...row } of saved) {
      if (!Number.isInteger(position) || !batch[position] || rows[position]) {
        throw new Error("Unknown request insert position");
      }
      rows[position] = row;
    }
    for (const [index, item] of batch.entries()) item.resolve(rows[index]);
  } catch (error) {
    const details = findSafeDatabaseError(error);
    // Only a definite statement rollback on a row error permits splitting.
    // A lost connection could mean COMMIT already succeeded.
    if (details?.code?.match(/^(22|23)/)) {
      const mid = Math.floor(batch.length / 2);
      await Promise.all([flush(batch.slice(0, mid)), flush(batch.slice(mid))]);
      return;
    }
    // Never pass another user's SQL arguments through to a request handler.
    const failure =
      details?.kind === "admission"
        ? new DbPoolAdmissionError(details.pool ?? "data", details.maxOutstanding ?? 0)
        : new Error("Could not store request batch");
    for (const item of batch) item.reject(failure);
  }
}
