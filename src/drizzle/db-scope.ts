import "server-only";

import { AsyncLocalStorage } from "node:async_hooks";

const globalForDbScope = globalThis as typeof globalThis & {
  __CCH_DATA_DB_SCOPE__?: AsyncLocalStorage<"data">;
};
const dataDbScope = globalForDbScope.__CCH_DATA_DB_SCOPE__ ?? new AsyncLocalStorage<"data">();
globalForDbScope.__CCH_DATA_DB_SCOPE__ = dataDbScope;

export function inDataDbScope(): boolean {
  return dataDbScope.getStore() === "data";
}

export function runWithDataDbScope<T>(callback: () => T): T {
  return dataDbScope.run("data", callback);
}

export function withDataDbScope<TArgs extends unknown[], TResult>(
  handler: (...args: TArgs) => TResult
): (...args: TArgs) => TResult {
  return (...args) => runWithDataDbScope(() => handler(...args));
}
