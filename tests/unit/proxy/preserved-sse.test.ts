// @vitest-environment node
import { PassThrough } from "node:stream";
import { gzipSync, zstdCompressSync } from "node:zlib";
import { describe, expect, it, vi } from "vitest";
import {
  PreservedResponse,
  takeOriginal,
  transferResponseEncoding,
  watchStreamIdle,
} from "@/app/v1/_lib/proxy/preserved-response";
import {
  type ContentCoding,
  withResponseCompression,
} from "@/app/v1/_lib/proxy/response-compression";
import { upstreamBody } from "@/app/v1/_lib/proxy/upstream-compression";
import { getMemoryGovernor } from "@/lib/memory/governor";
import { withEncodingTarget } from "../../../server-lib/response-encoding";

function incoming(
  coding: ContentCoding,
  limit = 65536,
  timeout?: ConstructorParameters<typeof PreservedResponse>[3]
) {
  const source = new PassThrough();
  const headers = new Headers({
    "content-type": timeout ? "application/json" : "text/event-stream",
    "cache-control": "no-transform",
    "content-encoding": coding,
    etag: '"abc"',
  });
  const saved = new PreservedResponse(coding, new Headers(headers), limit, timeout);
  const plain = upstreamBody(source, headers, 1, "test", () => saved.tap);
  const response = new Response(plain, { headers });
  saved.bind(response);
  return { source, response };
}

describe("Node 禁止转换的压缩 SSE", () => {
  it.each(["gzip", "zstd"] as const)("首包检查后发送原始 %s 帧，计费读取明文", async (coding) => {
    const { source, response } = incoming(coding);
    const encode = coding === "gzip" ? gzipSync : zstdCompressSync;
    const first = encode("data: first\n\n");
    const last = encode("data: last\n\n");
    source.write(first);
    const gate = response.body!.getReader();
    const prefix = (await gate.read()).value!;
    expect(new TextDecoder().decode(prefix)).toBe("data: first\n\n");
    gate.releaseLock();
    const afterGate = response.body!.pipeThrough(new TransformStream<Uint8Array, Uint8Array>());
    const wrapped = transferResponseEncoding(response, new Response(afterGate, response));
    expect(takeOriginal(response)).toBeUndefined();
    const observed: string[] = [];
    const route = withResponseCompression((request) => {
      const meter = wrapped.body!.pipeThrough(
        new TransformStream({
          transform(chunk, controller) {
            observed.push(new TextDecoder().decode(chunk));
            controller.enqueue(chunk);
          },
        })
      );
      return takeOriginal(wrapped)!.deliver(request, new Response(meter, wrapped));
    });
    const target = { req: { headers: {} }, setHeader: vi.fn() };
    const result: Response = await withEncodingTarget(target, () =>
      route(
        new Request("http://local/", {
          headers: { "accept-encoding": `${coding}, identity;q=0` },
        })
      )
    );
    expect(target.setHeader).toHaveBeenCalledWith("Content-Encoding", coding);
    expect(result.headers.get("etag")).toBe('"abc"');
    const client = result.body!.getReader();
    expect(Buffer.from((await client.read()).value!)).toEqual(first);
    source.end(last);
    expect(Buffer.from((await client.read()).value!)).toEqual(last);
    expect((await client.read()).done).toBe(true);
    expect(observed.join("")).toBe("data: last\n\n");
  });

  it("客户端拒绝上游原始编码时终止解码", async () => {
    const { source, response } = incoming("zstd");
    const request = new Request("http://local/", { headers: { "accept-encoding": "gzip" } });
    expect(takeOriginal(response)!.deliver(request, response).status).toBe(406);
    await vi.waitFor(() => expect(source.destroyed).toBe(true));
  });

  it("模拟流式丢弃原始帧后继续解码，不再占用首包预算", async () => {
    const { source, response } = incoming("gzip", 32);
    takeOriginal(response)!.discardWire();
    source.end(gzipSync('{"ok":true}'));
    expect(await response.json()).toEqual({ ok: true });
  });

  it("首包受预算限制", async () => {
    const { source, response } = incoming("gzip", 32);
    source.end(gzipSync("data: prefix\n\n"));
    await expect(response.text()).rejects.toThrow();
    expect(() =>
      takeOriginal(response)!.deliver(new Request("http://local/"), new Response("ok"))
    ).toThrow();
  });

  it("明文已结束但客户端尚未读完时仍可取消", async () => {
    const { source, response } = incoming("gzip");
    source.end(gzipSync("data: complete\n\n"));
    await response.text();
    const observed = new Response("done");
    const client = takeOriginal(response)!.deliver(new Request("http://local/"), observed);
    await vi.waitFor(() => expect(observed.body?.locked).toBe(false));
    await expect(client.body!.cancel()).resolves.toBeUndefined();
  });

  it("客户端读取分支中止时，继续为后台计费解码剩余帧", async () => {
    const { source, response } = incoming("gzip");
    const meter = response.text();
    let disconnect!: () => void;
    const observed = new Response(
      new ReadableStream({
        start(controller) {
          disconnect = () => controller.error(new Error("disconnected"));
        },
      })
    );
    const client = takeOriginal(response)!.deliver(new Request("http://local/"), observed);
    expect(client.headers.get("content-encoding")).toBe("gzip");
    source.write(gzipSync("first"));
    disconnect();
    await expect(client.text()).rejects.toThrow("disconnected");
    source.end(gzipSync("last"));
    expect(await meter).toBe("firstlast");
  });

  it("原始 JSON 停读时暂停上游总超时，恢复读取或取消时归还计时权", async () => {
    const timeout = { pauseResponseTimeout: vi.fn(), resumeResponseTimeout: vi.fn() };
    const { source, response } = incoming("gzip", 65536, timeout);
    const client = takeOriginal(response)!.deliver(new Request("http://local/"), response);
    source.write(gzipSync('{"value":'));
    expect(timeout.pauseResponseTimeout).toHaveBeenCalledOnce();
    expect(timeout.resumeResponseTimeout).not.toHaveBeenCalled();
    const reader = client.body!.getReader();
    await reader.read();
    expect(timeout.resumeResponseTimeout).toHaveBeenCalledOnce();
    source.end(gzipSync("1}"));
    expect(timeout.pauseResponseTimeout).toHaveBeenCalledTimes(2);
    await reader.cancel();
    expect(timeout.resumeResponseTimeout).toHaveBeenCalledTimes(2);
  });

  it("从上游静默时间中扣除等待客户端读取的时间", async () => {
    vi.useFakeTimers();
    try {
      const { source, response } = incoming("gzip");
      const saved = takeOriginal(response)!;
      const client = saved.deliver(new Request("http://local/"), response);
      const idle = vi.fn();
      watchStreamIdle(idle, 100, saved);
      vi.advanceTimersByTime(30);
      source.write(gzipSync("data: first\n\n"));
      vi.advanceTimersByTime(150);
      expect(idle).not.toHaveBeenCalled();
      const reader = client.body!.getReader();
      await reader.read();
      vi.advanceTimersByTime(69);
      expect(idle).not.toHaveBeenCalled();
      vi.advanceTimersByTime(1);
      expect(idle).toHaveBeenCalledOnce();
      await reader.cancel();
    } finally {
      vi.useRealTimers();
    }
  });

  it("首包分块交付时只归还已读块的额度，保留排队中的块", async () => {
    const governor = getMemoryGovernor();
    const baseline = governor.snapshot().usedBytes;
    const reserved = () => governor.snapshot().usedBytes - baseline;
    const { source, response } = incoming("gzip");
    const first = gzipSync("data: first\n\n");
    const second = gzipSync("data: second\n\n");
    source.write(first);
    source.end(second);
    await response.text();
    const total = reserved();
    const client = takeOriginal(response)!.deliver(
      new Request("http://local/"),
      new Response("done")
    );
    const reader = client.body!.getReader();
    expect(reserved()).toBe(total);
    expect((await reader.read()).value).toEqual(first);
    expect(reserved()).toBeGreaterThanOrEqual(second.length);
    expect(reserved()).toBeLessThanOrEqual(total - first.length);
    expect((await reader.read()).value).toEqual(second);
    expect((await reader.read()).done).toBe(true);
    expect(reserved()).toBe(0);
  });

  it("多块首包从最后一次消费开始计算停读期限", async () => {
    vi.useFakeTimers();
    try {
      const { source, response } = incoming("gzip");
      const first = gzipSync("data: first\n\n");
      source.write(first);
      source.write(gzipSync("data: second\n\n"));
      source.write(gzipSync("data: third\n\n"));
      const client = takeOriginal(response)!.deliver(new Request("http://local/"), response);
      const reader = client.body!.getReader();
      await vi.advanceTimersByTimeAsync(10_000);
      expect((await reader.read()).value).toEqual(first);
      await vi.advanceTimersByTimeAsync(59_999);
      expect(source.destroyed).toBe(false);
      await vi.advanceTimersByTimeAsync(1);
      await expect(reader.read()).rejects.toMatchObject({ name: "AbortError" });
      expect(source.destroyed).toBe(true);
    } finally {
      vi.useRealTimers();
    }
  });

  it("客户端长期停读时释放压缩管道", async () => {
    vi.useFakeTimers();
    try {
      const { source, response } = incoming("gzip");
      const client = takeOriginal(response)!.deliver(new Request("http://local/"), response);
      source.write(gzipSync("data: first\n\n"));
      await vi.advanceTimersByTimeAsync(60_000);
      await expect(client.text()).rejects.toMatchObject({ name: "AbortError" });
      expect(source.destroyed).toBe(true);
    } finally {
      vi.useRealTimers();
    }
  });
});
