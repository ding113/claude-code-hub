// @vitest-environment node
import { createServer } from "node:http";
import { Readable } from "node:stream";
import { text } from "node:stream/consumers";
import { gunzipSync, gzipSync, zstdCompressSync, zstdDecompressSync } from "node:zlib";
import { afterEach, describe, expect, it, vi } from "vitest";
import { ProxyForwarder } from "@/app/v1/_lib/proxy/forwarder";
import { takeOriginal } from "@/app/v1/_lib/proxy/preserved-sse";
import {
  ACCEPT_ENCODINGS,
  encodingPreferences,
  upstreamAcceptEncoding,
  withResponseCompression,
} from "@/app/v1/_lib/proxy/response-compression";
import type { ProxySession } from "@/app/v1/_lib/proxy/session";
import {
  observeStreamEncoding,
  observeUploadSupport,
  planStreamEncoding,
  planUpload,
  upstreamBody,
  type UploadPlan,
} from "@/app/v1/_lib/proxy/upstream-compression";
import { MultiFrameDecoder } from "@/lib/zstd-stream";
import { executeProviderTest } from "@/lib/provider-testing/test-service";
import { withEncodingTarget } from "../../../server-lib/response-encoding";

const forward = (
  ProxyForwarder as unknown as {
    fetchWithoutAutoDecode(
      url: string,
      init: RequestInit & {
        uploadPlan: UploadPlan;
        streamEncoding?: ReturnType<typeof planStreamEncoding>;
      },
      providerId: number,
      providerName: string,
      session?: ProxySession
    ): Promise<Response>;
  }
).fetchWithoutAutoDecode;
const json = JSON.stringify({ input: "压缩测试".repeat(500) });

describe("上游请求和响应独立协商", () => {
  afterEach(() => {
    vi.useRealTimers();
  });

  const cases = [
    ["identity", "both", null],
    ["gzip", "both", "gzip"],
    ["gzip, deflate, br", "both", "gzip"],
    ["zstd", "both", "zstd"],
    ["zstd, gzip;q=0.5, identity;q=0", "both", "zstd"],
    ["zstd,gzip", "both", "zstd"],
    ["zstd,gzip", "gzip", "gzip"],
    ["zstd,gzip", "identity", null],
  ] as const;
  it.each(cases)(
    "禁止转换的 SSE 按客户端 %s 和上游 %s 协商，按 %s 原样传递并保留计量",
    async (accept, support, coding) => {
      const payload = 'event: response.completed\ndata: {"usage":{"total_tokens":3}}\n\n';
      const server = createServer((req, res) => {
        req.resume();
        // 模拟上游在两者等权时选 gzip，只有明确表达偏好才选 zstd。
        const { gzip, zstd } = encodingPreferences(req.headers["accept-encoding"] ?? null);
        const preferZstd = support === "both" && zstd > gzip;
        const allowGzip = support !== "identity" && gzip > 0;
        const selected = preferZstd ? "zstd" : allowGzip ? "gzip" : null;
        res.setHeader("Content-Type", "text/event-stream");
        res.setHeader("Cache-Control", "no-cache, no-transform");
        if (selected) res.setHeader("Content-Encoding", selected);
        res.end(
          selected === "zstd"
            ? zstdCompressSync(payload)
            : selected === "gzip"
              ? gzipSync(payload)
              : payload
        );
      });
      await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
      try {
        const { port } = server.address() as import("node:net").AddressInfo;
        const url = `http://127.0.0.1:${port}/v1/responses`;
        const request = new Request(url, {
          method: "POST",
          headers: { "accept-encoding": accept, "content-type": "application/json" },
        });
        const target = { req: { headers: {} }, setHeader: vi.fn() };
        let metered = "";
        const result: Response = await withEncodingTarget(target, async () => {
          const response = await forward(
            url,
            {
              method: "POST",
              body: "{}",
              headers: new Headers({
                "accept-encoding": upstreamAcceptEncoding(request.method, request.headers),
                "content-type": "application/json",
              }),
              uploadPlan: planUpload(2, url),
            },
            2,
            "test",
            {
              provider: { providerType: "codex" },
              originalFormat: "response",
              headers: request.headers,
              request: { message: { stream: true } },
              shouldPersistSessionDebugArtifacts: () => false,
            } as unknown as ProxySession
          );
          const observed = new Response(
            response.body!.pipeThrough(
              new TransformStream({
                transform(chunk, controller) {
                  metered += new TextDecoder().decode(chunk);
                  controller.enqueue(chunk);
                },
              })
            ),
            response
          );
          return withResponseCompression(
            () => takeOriginal(response)?.deliver(request, observed) ?? observed
          )(request);
        });
        expect(result.status).toBe(200);
        expect(result.headers.get("cache-control")).toBe("no-cache, no-transform");
        expect(result.headers.get("content-encoding")).toBe(coding);
        const wire = await result.bytes();
        const plain =
          coding === "zstd"
            ? zstdDecompressSync(wire)
            : coding === "gzip"
              ? gunzipSync(wire)
              : Buffer.from(wire);
        expect(plain.toString()).toBe(payload);
        await vi.waitFor(() => expect(metered).toBe(payload));
      } finally {
        server.closeAllConnections();
        await new Promise((resolve) => server.close(resolve));
      }
    }
  );

  it("上游忽略权重时在后续请求优先使用 zstd，失去支持后恢复 gzip，不重放 POST", async () => {
    const seen: string[] = [];
    const server = createServer((req, res) => {
      req.resume();
      const accept = req.headers["accept-encoding"] as string;
      seen.push(accept);
      const gzip = accept.includes("gzip");
      const zstd = !gzip && seen.length <= 3;
      const event = "data: ok\n\n";
      res.setHeader("content-type", "text/event-stream");
      res.setHeader("cache-control", "no-transform");
      if (gzip || zstd) res.setHeader("content-encoding", gzip ? "gzip" : "zstd");
      res.end(gzip ? gzipSync(event) : zstd ? zstdCompressSync(event) : event);
    });
    await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
    try {
      const { port } = server.address() as import("node:net").AddressInfo;
      const url = `http://127.0.0.1:${port}/v1/responses`;
      const both = "zstd, gzip;q=0.8";
      for (let i = 0; i < 6; i++) {
        const headers = new Headers({ "accept-encoding": both });
        const init = {
          method: "POST",
          body: json,
          headers,
          streamEncoding: planStreamEncoding(3, url, headers),
          uploadPlan: planUpload(3, url),
        };
        expect(await (await forward(url, init, 3, "test")).text()).toBe("data: ok\n\n");
      }
      expect(seen).toEqual([both, "zstd", "zstd", "zstd", both, both]);
    } finally {
      server.closeAllConnections();
      await new Promise<void>((resolve) => server.close(() => resolve()));
    }
  });

  it("Go 直发按原编码学习，隔离资源和并发尝试，不剥夺必需的 gzip 回退", () => {
    vi.useFakeTimers();
    const both = "zstd, gzip;q=0.8";
    const plan = (accept = both, id = 1, path = "/stream") => {
      const headers = new Headers({ "accept-encoding": accept });
      const state = planStreamEncoding(id, path, headers);
      return { state, accept: headers.get("accept-encoding") };
    };
    const sse = new Headers({
      "content-type": "text/event-stream",
      "cache-control": "no-transform",
    });
    observeStreamEncoding(plan().state!, 200, sse, "gzip");
    for (const value of ["gzip", "identity", "gzip, zstd;q=0.5", `${both}, identity;q=0`]) {
      expect(plan(value).accept).toBe(value);
    }
    expect(plan(both, 2).accept).toBe(both);
    expect(plan(both, 1, "/other").accept).toBe(both);
    const attempt = plan();
    expect(attempt.accept).toBe("zstd");
    expect(plan().accept).toBe(both);
    observeStreamEncoding(attempt.state!, 200, sse, "zstd");
    expect(plan().accept).toBe("zstd");
    observeStreamEncoding(plan().state!, 406, new Headers());
    expect(plan().accept).toBe(both);
    vi.advanceTimersByTime(300_000);
    expect(plan().state).toBeDefined();
  });

  it("只采纳同一供应商、同一资源的明确声明，五分钟后重新协商", () => {
    vi.useFakeTimers();
    const plan = planUpload(1, "/test");
    expect(observeUploadSupport(plan, 500, "gzip")).toBeNull();
    expect(observeUploadSupport(plan, 200, null)).toBeNull();
    expect(observeUploadSupport(plan, 200, "zstd, gzip")).toBe("zstd");
    expect(planUpload(1, "/test").coding).toBe("zstd");
    expect(planUpload(1, "/test?x=1").coding).toBeNull();
    expect(planUpload(2, "/test").coding).toBeNull();
    vi.advanceTimersByTime(300_000);
    expect(planUpload(1, "/test").coding).toBeNull();
    expect(planUpload(1, "/test", { "Content-Encoding": "{{header.x}}" }).coding).toBeNull();
  });

  it("按上游响应启用上传压缩，415 仅重新编码一次，错误正文也先解压", async () => {
    const seen: { coding?: string; body: string; accept?: string; transfer?: string }[] = [];
    const server = createServer(async (req, res) => {
      const chunks: Buffer[] = [];
      for await (const chunk of req) chunks.push(chunk);
      const wire = Buffer.concat(chunks);
      const coding = req.headers["content-encoding"];
      const plain =
        coding === "zstd" ? zstdDecompressSync(wire) : coding === "gzip" ? gunzipSync(wire) : wire;
      seen.push({
        coding,
        body: plain.toString(),
        accept: req.headers["accept-encoding"]?.toString(),
        transfer: req.headers["transfer-encoding"],
      });
      const n = seen.length;
      if (n === 1) res.setHeader("Accept-Encoding", "zstd, gzip");
      if (n === 2) res.setHeader("Accept-Encoding", "gzip");
      if (n === 4 || n === 7) res.setHeader("Accept-Encoding", "identity");
      if (n === 5) res.setHeader("Accept-Encoding", "zstd, identity;q=0");
      if (n === 2 || n === 4 || n === 5 || n === 7) res.statusCode = 415;
      if (n === 6) res.statusCode = 429;
      const data = JSON.stringify({ n });
      res.setHeader("Content-Type", "application/json");
      res.setHeader("Content-Encoding", n === 3 ? "gzip, identity" : "zstd");
      res.setHeader("ETag", '"old"');
      res.end(n === 3 ? gzipSync(data) : zstdCompressSync(data));
    });
    await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
    try {
      const { port } = server.address() as import("node:net").AddressInfo;
      const url = `http://127.0.0.1:${port}/v1/responses`;
      for (const [n, status] of [
        [1, 200],
        [3, 200],
        [5, 415],
        [6, 429],
      ]) {
        const response = await forward(
          url,
          {
            method: "POST",
            body: json,
            headers: new Headers({
              "accept-encoding": ACCEPT_ENCODINGS,
              "content-type": "application/json",
            }),
            uploadPlan: planUpload(1, url),
          },
          1,
          "test"
        );
        expect(response.status).toBe(status);
        expect(response.headers.has("content-encoding")).toBe(false);
        expect(response.headers.has("content-length")).toBe(false);
        expect(response.headers.has("etag")).toBe(false);
        expect(await response.json()).toEqual({ n });
      }
      expect(seen.map((request) => request.coding)).toEqual([
        undefined,
        "zstd",
        "gzip",
        "gzip",
        undefined,
        "zstd",
      ]);
      for (const request of seen) {
        expect(request.accept).toBe("zstd, gzip");
        expect(request.body).toBe(json);
      }
      const probe = await executeProviderTest({
        providerUrl: new URL(url).origin,
        providerType: "codex",
        apiKey: "placeholder",
        customHeaders: { "Content-Encoding": "zstd" },
        customPayload: json,
      });
      expect(seen[6]).toMatchObject({ coding: "zstd", body: json, transfer: "chunked" });
      expect(seen[7]).toMatchObject({ coding: undefined, body: json });
      expect(probe.httpStatusCode).toBe(200);
    } finally {
      server.closeAllConnections();
      await new Promise((resolve) => server.close(resolve));
    }
  });

  it("管理员可指定首包使用的编码，拒绝后更新缓存", () => {
    const configured = { "Content-Encoding": "ZSTD" };
    const plan = planUpload(1, "/configured", configured);
    expect(plan.coding).toBe("zstd");
    expect(observeUploadSupport(plan, 415, "zstd")).toBe("zstd");
    expect(observeUploadSupport(plan, 415, null)).toBe("zstd");
    expect(observeUploadSupport(plan, 415, "br, identity;q=0")).toBe("zstd");
    expect(observeUploadSupport(plan, 415, "gzip, zstd;q=0.3")).toBe("zstd");
    expect(observeUploadSupport(plan, 415, "identity")).toBeNull();
    expect(planUpload(1, "/configured", configured).coding).toBeNull();
    expect(planUpload(1, "/configured", { "content-encoding": "gzip" }).coding).toBe("gzip");
  });

  it("压缩上传探测显示重定向状态且不自动重发请求体", async () => {
    let attempts = 0;
    const server = createServer((req, res) => {
      ++attempts;
      req.resume();
      res.writeHead(307, { location: "/other" }).end();
    });
    await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
    try {
      const { port } = server.address() as import("node:net").AddressInfo;
      const probe = await executeProviderTest({
        providerUrl: `http://127.0.0.1:${port}`,
        providerType: "codex",
        apiKey: "placeholder",
        customHeaders: { "Content-Encoding": "gzip" },
        customPayload: json,
      });
      expect(probe).toMatchObject({ success: false, httpStatusCode: 307 });
      expect(attempts).toBe(1);
    } finally {
      server.closeAllConnections();
      await new Promise((resolve) => server.close(resolve));
    }
  });

  it("连续 zstd 帧跨输入块时不丢失后续数据，兼容旧版 Node", async () => {
    const wire = Buffer.concat([
      zstdCompressSync(json),
      zstdCompressSync("second"),
      zstdCompressSync("end"),
    ]);
    const source = () => Readable.from([wire.subarray(0, 5), wire.subarray(5)]);
    const headers = new Headers({ "content-encoding": "zstd" });
    expect(await new Response(upstreamBody(source(), headers, 1, "test")).text()).toBe(
      `${json}secondend`
    );
    expect(await text(source().pipe(new MultiFrameDecoder({})))).toBe(`${json}secondend`);
  });

  it("损坏的 zstd 帧向读者报告错误，取消解码时关闭上游", async () => {
    const decode = (source: Readable) =>
      upstreamBody(source, new Headers({ "content-encoding": "ZSTD" }), 1, "test");
    await expect(
      new Response(decode(Readable.from([Buffer.from("bad frame")]))).text()
    ).rejects.toThrow();
    const pending = new Readable({ read() {} });
    await decode(pending).cancel();
    await vi.waitFor(() => expect(pending.destroyed).toBe(true));
  });

  it("非流式 gzip 响应缺失尾部时报告错误", async () => {
    const source = Readable.from([gzipSync(json).subarray(0, -4)]);
    const headers = new Headers({ "content-type": "application/json", "content-encoding": "gzip" });
    await expect(new Response(upstreamBody(source, headers, 1, "test")).text()).rejects.toThrow();
  });
});
