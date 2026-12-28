// @vitest-environment node
import { zstdDecompressSync } from "node:zlib";
import { afterEach, describe, expect, it, vi } from "vitest";
import { encodedUpload } from "@/app/v1/_lib/proxy/upstream-compression";
import * as levels from "@/app/v1/_lib/proxy/zstd-level";
import { createLevelSelector, levelForCpu } from "@/app/v1/_lib/proxy/zstd-level";

describe("按 CPU 负载选择 zstd 等级", () => {
  afterEach(() => {
    vi.useRealTimers();
  });

  it.each([
    [0, 3],
    [0.45, 2],
    [0.8, 2],
    [0.85, 2],
    [0.86, 1],
    [0.95, 1],
    [0.96, -1],
  ])("CPU 占用 %s 时选 %d 级", (load, expected) => {
    expect(levelForCpu(load)).toBe(expected);
  });

  it("并发请求共用采样，空闲时停止，无法采样时使用 2 级", () => {
    vi.useFakeTimers();
    const read = vi
      .fn()
      .mockReturnValueOnce({ used: 50, total: 100 })
      .mockReturnValueOnce({ used: 130, total: 200 })
      .mockReturnValueOnce({ used: 228, total: 300 })
      .mockImplementation(() => {
        throw new Error("unavailable");
      });
    const select = createLevelSelector(() => read);
    expect(select()).toBe(2);
    expect(read).not.toHaveBeenCalled();
    vi.advanceTimersByTime(0);
    for (let i = 0; i < 10000; i++) select();
    expect(read).toHaveBeenCalledTimes(1);
    vi.advanceTimersByTime(1000);
    expect(select()).toBe(2);
    vi.advanceTimersByTime(1000);
    expect(select()).toBe(-1);
    vi.advanceTimersByTime(1000);
    expect(select()).toBe(2);
    vi.advanceTimersByTime(3000);
    expect(read).toHaveBeenCalledTimes(5);
    expect(vi.getTimerCount()).toBe(0);
  });

  it("高负载时实际使用快速模式，避免 Node 把 -1 当作默认等级", async () => {
    const level = vi.spyOn(levels, "zstdLevel");
    const body = JSON.stringify(
      Array.from({ length: 500 }, (_, id) => ({ id, text: `content${id}` }))
    );
    async function compress(value: number) {
      level.mockReturnValue(value);
      const chunks: Buffer[] = [];
      for await (const chunk of encodedUpload(body, "zstd")) chunks.push(chunk);
      return Buffer.concat(chunks);
    }
    const fast = await compress(-1);
    expect(zstdDecompressSync(fast).toString()).toBe(body);
    expect(fast.equals(await compress(3))).toBe(false);
  });
});
