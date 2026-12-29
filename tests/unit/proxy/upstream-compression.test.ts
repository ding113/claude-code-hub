// @vitest-environment node
import { createServer } from "node:http";
import { randomBytes } from "node:crypto";
import { Readable } from "node:stream";
import { text } from "node:stream/consumers";
import {
  brotliCompressSync,
  brotliDecompressSync,
  gunzipSync,
  gzipSync,
  zstdCompressSync,
  zstdDecompressSync,
} from "node:zlib";
import { afterEach, describe, expect, it, vi } from "vitest";
import { ProxyForwarder } from "@/app/v1/_lib/proxy/forwarder";
import { takeDecodedResponse, takeOriginal } from "@/app/v1/_lib/proxy/preserved-response";
import {
  ACCEPT_ENCODINGS,
  encodingPreferences,
  upstreamAcceptEncoding,
  withResponseCompression,
} from "@/app/v1/_lib/proxy/response-compression";
import type { ProxySession } from "@/app/v1/_lib/proxy/session";
import * as streamGate from "@/app/v1/_lib/proxy/stream-gate/stream-content-gate";
import { ProxyResponseHandler } from "@/app/v1/_lib/proxy/response-handler";
import {
  observeStreamEncoding,
  planStreamEncoding,
  planUpload,
  sendWithUploadFallback,
  upstreamBody,
  type UploadPlan,
} from "@/app/v1/_lib/proxy/upstream-compression";
import { MultiFrameDecoder } from "@/lib/zstd-stream";
import { executeProviderTest } from "@/lib/provider-testing/test-service";
import { withEncodingTarget } from "../../../server-lib/response-encoding";

vi.mock("@/lib/config", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@/lib/config")>()),
  getCachedSystemSettings: async () => ({ enableCompressionProbe: false }),
}));

const probeUpload = (id: number, url: string, customHeaders?: Record<string, string>) =>
  planUpload(id, url, customHeaders, true);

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
const compress = { br: brotliCompressSync, gzip: gzipSync, zstd: zstdCompressSync };
const decompress = { br: brotliDecompressSync, gzip: gunzipSync, zstd: zstdDecompressSync };

describe("上游请求和响应独立协商", () => {
  afterEach(() => {
    vi.useRealTimers();
  });

  const cases = [
    ["identity", "both", null],
    ["gzip", "both", "gzip"],
    ["gzip, identity;q=0", "gzip-or-identity", "gzip"],
    ["gzip, deflate, br", "both", "gzip"],
    ["gzip, deflate, br", "br", "br"],
    ["br, identity;q=0", "br", "br"],
    ["zstd,gzip", "br", null],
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
        const { gzip, zstd, br, identity } = encodingPreferences(
          req.headers["accept-encoding"] ?? null
        );
        const preferZstd = support === "both" && zstd > gzip;
        // 有些供应商同权时选择明文，禁止转码时下游可能拒收。
        const allowGzip =
          support === "gzip-or-identity"
            ? gzip > identity
            : (support === "both" || support === "gzip") && gzip > 0;
        const selected =
          support === "br" && br ? "br" : preferZstd ? "zstd" : allowGzip ? "gzip" : null;
        res.setHeader("Content-Type", "text/event-stream");
        res.setHeader("Cache-Control", "no-cache, no-transform");
        if (selected) res.setHeader("Content-Encoding", selected);
        res.end(selected ? compress[selected](payload) : payload);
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
        const plain = coding ? decompress[coding](wire) : Buffer.from(wire);
        expect(plain.toString()).toBe(payload);
        await vi.waitFor(() => expect(metered).toBe(payload));
      } finally {
        server.closeAllConnections();
        await new Promise((resolve) => server.close(resolve));
      }
    }
  );

  it.each([200, 201, 202])(
    "只接受 br 的客户端收到禁止转换的原始 JSON（%i），内部仍能读取明文",
    async (status) => {
      const payload = JSON.stringify({ input: randomBytes(4096).toString("base64") });
      const wire = brotliCompressSync(payload);
      const server = createServer((req, res) => {
        req.resume();
        res
          .writeHead(status, {
            "content-type": "application/json",
            "content-encoding": "br",
            "cache-control": "no-transform",
          })
          .end(wire);
      });
      await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
      // 回放校验会在交付前读取完整 JSON，正文可以大于流式首包限制。
      const caps = vi
        .spyOn(streamGate, "resolveStreamGateCaps")
        .mockReturnValue({ prebufferByteCap: 1024, prebufferEventCap: 64 });
      const handler = vi
        .spyOn(
          ProxyResponseHandler as unknown as {
            handleNonStream(session: ProxySession, response: Response): Promise<Response>;
          },
          "handleNonStream"
        )
        .mockImplementation(async (_, response) => {
          expect(await response.clone().text()).toBe(payload);
          return response;
        });
      try {
        const { port } = server.address() as import("node:net").AddressInfo;
        const url = `http://127.0.0.1:${port}/v1/responses`;
        const request = new Request(url, {
          method: "POST",
          headers: { "accept-encoding": "br, identity;q=0" },
        });
        const session = {
          provider: { providerType: "codex" },
          originalFormat: "response",
          headers: request.headers,
          context: { req: { raw: request } },
          request: { message: { stream: true } },
          replayState: { role: "owner" },
          shouldPersistSessionDebugArtifacts: () => false,
        } as unknown as ProxySession;
        const route = withResponseCompression(async () => {
          const response = await forward(
            url,
            {
              method: "POST",
              body: "{}",
              headers: request.headers,
              uploadPlan: planUpload(4, url),
            },
            4,
            "test",
            session
          );
          return ProxyResponseHandler.dispatch(session, response);
        });
        const target = { req: { headers: {} }, setHeader: vi.fn() };
        const result: Response = await withEncodingTarget(target, () => route(request));
        expect(result.status).toBe(status);
        expect(result.headers.get("content-encoding")).toBe("br");
        expect(Buffer.from(await result.bytes())).toEqual(wire);
      } finally {
        caps.mockRestore();
        handler.mockRestore();
        server.closeAllConnections();
        await new Promise<void>((resolve) => server.close(() => resolve()));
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
        init.streamEncoding?.confirmEncoding?.();
      }
      expect(seen).toEqual([both, "zstd", "zstd", "zstd", both, both]);
    } finally {
      server.closeAllConnections();
      await new Promise<void>((resolve) => server.close(() => resolve()));
    }
  });

  it("探测收到 200 和损坏的 zstd 帧时，保持正常协商，不重发请求", async () => {
    const both = "zstd, br;q=0.9, gzip;q=0.8";
    const seen: string[] = [];
    const server = createServer((req, res) => {
      req.resume();
      seen.push(String(req.headers["accept-encoding"]));
      res.writeHead(200, { "content-type": "text/event-stream", "content-encoding": "zstd" });
      res.end("invalid zstd");
    });
    await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
    try {
      const { port } = server.address() as import("node:net").AddressInfo;
      const url = `http://127.0.0.1:${port}/v1/responses`;
      const plan = () => {
        const headers = new Headers({ "accept-encoding": both });
        return { headers, streamEncoding: planStreamEncoding(8, url, headers) };
      };
      const initial = plan().streamEncoding!;
      observeStreamEncoding(
        initial,
        200,
        new Headers({
          "content-type": "text/event-stream",
          "cache-control": "no-transform",
          "content-encoding": "gzip",
        })
      );
      initial.confirmEncoding!();
      const response = await forward(
        url,
        {
          ...plan(),
          method: "POST",
          body: json,
          uploadPlan: planUpload(8, url),
        },
        8,
        "test"
      );
      expect(plan().headers.get("accept-encoding")).toBe(both);
      await expect(response.text()).rejects.toThrow();
      expect(plan().headers.get("accept-encoding")).toBe(both);
      expect(seen).toEqual(["zstd"]);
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
    const initial = plan().state!;
    observeStreamEncoding(initial, 200, sse, "gzip");
    expect(plan().accept).toBe(both);
    initial.confirmEncoding!();
    for (const value of ["gzip", "identity", "gzip, zstd;q=0.5", `${both}, identity;q=0`]) {
      expect(plan(value).accept).toBe(value);
    }
    expect(plan(both, 2).accept).toBe(both);
    expect(plan(both, 1, "/other").accept).toBe(both);
    const attempt = plan();
    expect(attempt.accept).toBe("zstd");
    expect(plan().accept).toBe(both);
    observeStreamEncoding(attempt.state!, 200, sse, "zstd");
    expect(plan().accept).toBe(both);
    attempt.state!.confirmEncoding!();
    expect(plan().accept).toBe("zstd");
    observeStreamEncoding(plan().state!, 406, new Headers());
    expect(plan().accept).toBe(both);
    vi.advanceTimersByTime(11 * 60 * 60 * 1000);
    expect(plan().state).toBeUndefined();
    vi.advanceTimersByTime(2 * 60 * 60 * 1000);
    expect(plan().state).toBeDefined();
  });

  it("禁止转换的 br 也触发单次 zstd 协商，保留客户端的回退约束", () => {
    const accept = "zstd, *;q=0.5, identity;q=0.2";
    const headers = new Headers({ "accept-encoding": accept });
    const plan = (client = accept) => planStreamEncoding(2, "/br", headers, client);
    const initial = plan()!;
    observeStreamEncoding(
      initial,
      200,
      new Headers({
        "content-type": "text/event-stream",
        "cache-control": "no-transform",
        "content-encoding": "BR, identity",
      })
    );
    initial.confirmEncoding!();
    expect(plan("br, gzip")).toBeUndefined();
    expect(plan("zstd, br, identity;q=0")).toBeUndefined();
    expect(headers.get("accept-encoding")).toBe(accept);
    expect(plan()?.zstdOnly).toBe(true);
    expect(headers.get("accept-encoding")).toBe("zstd, identity;q=0.2");
  });

  it("默认按资源学习成功响应的声明，标准协商与主动探测互不影响", async () => {
    vi.useFakeTimers();
    const path = "/negotiate";
    const plan = () => planUpload(1, path);
    const initial = plan();
    expect(initial.coding).toBeNull();
    await sendWithUploadFallback(
      initial,
      async () => new Response(null, { headers: { "accept-encoding": "gzip, br, zstd" } })
    );
    expect(plan().coding).toBeNull();
    initial.confirmEncoding!();
    expect(plan().coding).toBe("zstd");
    expect(planUpload(2, path).coding).toBeNull();
    expect(planUpload(1, `${path}?other`).coding).toBeNull();
    const send = vi.fn(async (coding: string | null) =>
      coding === "zstd"
        ? new Response(null, { status: 415, headers: { "accept-encoding": "gzip" } })
        : new Response("ok")
    );
    const retry = plan();
    await sendWithUploadFallback(retry, send);
    expect(send.mock.calls).toEqual([["zstd"], ["gzip"]]);
    expect(plan().coding).toBe("zstd");
    retry.confirmEncoding!();
    expect(plan().coding).toBe("gzip");
    expect(probeUpload(1, path).coding).toBe("zstd");
    expect(planUpload(null, path).coding).toBeNull();
    vi.advanceTimersByTime(13 * 60 * 60 * 1000);
    expect(plan().coding).toBeNull();
  });

  it("关闭探测时尊重静态编码，不因无声明、正文诊断或媒体类型错误重试", async () => {
    const plan = planUpload(1, "/static", { "content-encoding": "br" });
    expect(plan.coding).toBe("br");
    for (const status of [400, 411, 415, 422]) {
      const send = vi.fn(async () => new Response("unsupported content encoding", { status }));
      expect((await sendWithUploadFallback(plan, send)).status).toBe(status);
      expect(send).toHaveBeenCalledOnce();
    }
    const reject = vi.fn(
      async () => new Response(null, { status: 415, headers: { "accept-encoding": "br, zstd" } })
    );
    await sendWithUploadFallback(plan, reject);
    expect(reject).toHaveBeenCalledOnce();
  });

  it("标准协商保留被上游接受的静态首选编码，明确排除时才改用其他编码", async () => {
    const plan = () => planUpload(1, "/prefer-gzip", { "Content-Encoding": "gzip" });
    for (const [hint, expected] of [
      ["zstd, gzip", "gzip"],
      ["zstd, gzip;q=0", "zstd"],
      ["zstd, gzip", "gzip"],
    ]) {
      const upload = plan();
      await sendWithUploadFallback(
        upload,
        async () => new Response("ok", { headers: { "accept-encoding": hint } })
      );
      upload.confirmEncoding?.();
      expect(plan().coding).toBe(expected);
    }
  });

  it("标准协商仅在明确拒绝明文时重试一次，管理员指定 identity 时不重试", async () => {
    const send = vi.fn(
      async (coding: string | null) =>
        new Response(null, {
          status: 415,
          headers: { "accept-encoding": coding ? "gzip" : "zstd, identity;q=0" },
        })
    );
    await sendWithUploadFallback(planUpload(1, "/required"), send);
    expect(send.mock.calls).toEqual([[null], ["zstd"]]);
    send.mockClear();
    await sendWithUploadFallback(
      probeUpload(1, "/required", { "Content-Encoding": "identity" }),
      send
    );
    expect(send.mock.calls).toEqual([[null]]);
  });

  it("主动探测先发 zstd，仅记忆同一供应商和 URL 成功的回退，约 12 小时后重试首选编码", async () => {
    vi.useFakeTimers();
    const plan = probeUpload(1, "/test");
    const seen: Array<string | null> = [];
    await sendWithUploadFallback(plan, async (coding) => {
      seen.push(coding);
      return coding === "gzip" ? new Response("ok") : new Response(null, { status: 415 });
    });
    expect(seen).toEqual(["zstd", "gzip"]);
    expect(probeUpload(1, "/test").coding).toBe("zstd");
    plan.confirmEncoding!();
    expect(planUpload(1, "/test").coding).toBeNull();
    expect(probeUpload(1, "/test?x=1").coding).toBe("zstd");
    expect(probeUpload(2, "/test").coding).toBe("zstd");
    vi.advanceTimersByTime(11 * 60 * 60 * 1000);
    expect(probeUpload(1, "/test").coding).toBe("gzip");
    vi.advanceTimersByTime(2 * 60 * 60 * 1000);
    expect(probeUpload(1, "/test").coding).toBe("zstd");
  });

  it("未声明能力时依次换用 gzip、br、明文，缓存明文并保留请求内容", async () => {
    const plan = probeUpload(1, "/plain");
    const seen: Array<string | null> = [];
    const response = await sendWithUploadFallback(plan, async (coding) => {
      seen.push(coding);
      if (coding === "zstd") return new Response("unsupported content encoding", { status: 400 });
      if (coding === "gzip")
        return Response.json({ error: "decompression failed" }, { status: 422 });
      if (coding) return new Response(null, { status: 415 });
      return new Response("ok");
    });
    expect(await response.text()).toBe("ok");
    expect(seen).toEqual(["zstd", "gzip", "br", null]);
    plan.confirmEncoding!();
    expect(probeUpload(1, "/plain").coding).toBeNull();
    const requireCompression = vi.fn(async (coding: string | null) =>
      coding
        ? new Response("ok")
        : new Response(null, { status: 415, headers: { "accept-encoding": "zstd, identity;q=0" } })
    );
    const plain = probeUpload(1, "/plain");
    await sendWithUploadFallback(plain, requireCompression);
    plain.confirmEncoding!();
    expect(requireCompression.mock.calls).toEqual([[null], ["zstd"]]);
    expect(probeUpload(1, "/plain").coding).toBe("zstd");
  });

  it.each([
    [400, "invalid model"],
    [400, '{"error":{"message":"Unknown model","model":"invalid_json"}}'],
    [422, '{"detail":[{"type":"string_type","input":"invalid_json"}]}'],
    [422, '{"detail":[{"type":"json_invalid","loc":["body","tool_config"]}]}'],
    [422, '{"detail":[{"type":"json_invalid","loc":["body",0,"args"]}]}'],
    [422, "invalid field length"],
    [429, "rate limited"],
    [502, "upstream unavailable"],
    [200, "success"],
  ] as const)("普通 HTTP %i 响应不重放且正文可读", async (status, message) => {
    const send = vi.fn(
      async () => new Response(message, { status, headers: { "accept-encoding": "gzip" } })
    );
    const result = await sendWithUploadFallback(probeUpload(1, "/ordinary"), send);
    expect(await result.text()).toBe(message);
    expect(send).toHaveBeenCalledOnce();
    expect(probeUpload(1, "/ordinary").coding).toBe("zstd");
  });

  it.each([
    { detail: "There was an error parsing the body" },
    { detail: [{ type: "json_invalid", loc: ["body", 0] }] },
    { error: { code: "invalid_json", message: "Bad request" } },
  ])("上游明确报告 JSON 解析失败时可回退 %o", async (error) => {
    const send = vi.fn(async (coding: string | null) =>
      coding === "zstd" ? Response.json(error, { status: 422 }) : new Response("ok")
    );
    await sendWithUploadFallback(planUpload(null, "/parse", null, true), send);
    expect(send.mock.calls).toEqual([["zstd"], ["gzip"]]);
  });

  it("错误正文断流时保留 HTTP 错误，不重放请求", async () => {
    const response = new Response(
      new ReadableStream({ start: (controller) => controller.error(new Error("disconnect")) }),
      { status: 400 }
    );
    const send = vi.fn(async () => response);
    expect(await sendWithUploadFallback(probeUpload(1, "/broken"), send)).toBe(response);
    expect(send).toHaveBeenCalledOnce();
  });

  it("压缩上传失败或取消时不继续重试，不记忆未验证的格式", async () => {
    const plan = probeUpload(1, "/aborted");
    const rejected = () => new Response(null, { status: 415 });
    const send = vi
      .fn()
      .mockResolvedValueOnce(rejected())
      .mockRejectedValueOnce(new Error("disconnect"));
    await expect(sendWithUploadFallback(plan, send)).rejects.toThrow("disconnect");
    expect(send).toHaveBeenCalledTimes(2);
    expect(probeUpload(1, "/aborted").coding).toBe("zstd");
    const controller = new AbortController();
    const cancel = vi.fn(async () => {
      controller.abort();
      return rejected();
    });
    expect((await sendWithUploadFallback(plan, cancel, controller.signal)).status).toBe(415);
    expect(cancel).toHaveBeenCalledOnce();
  });

  it("按上游拒绝信息重新编码，保留原始 JSON，错误正文也先解压", async () => {
    const seen: { coding?: string; body: string; accept?: string; transfer?: string }[] = [];
    const server = createServer(async (req, res) => {
      const chunks: Buffer[] = [];
      for await (const chunk of req) chunks.push(chunk);
      const wire = Buffer.concat(chunks);
      const coding = req.headers["content-encoding"];
      const plain =
        coding === "zstd" || coding === "br" || coding === "gzip" ? decompress[coding](wire) : wire;
      seen.push({
        coding,
        body: plain.toString(),
        accept: req.headers["accept-encoding"]?.toString(),
        transfer: req.headers["transfer-encoding"],
      });
      const n = seen.length;
      if (n === 1) res.setHeader("Accept-Encoding", "gzip");
      if (n === 2) res.setHeader("Accept-Encoding", "gzip, br");
      if (n === 3) res.setHeader("Accept-Encoding", "gzip");
      if (n === 4 || n === 7) res.setHeader("Accept-Encoding", "identity");
      if (n === 5) res.setHeader("Accept-Encoding", "zstd, identity;q=0");
      if (n === 2 || n === 4 || n === 5 || n === 7) res.statusCode = 415;
      if (n === 6) res.statusCode = 429;
      const data = JSON.stringify({ n });
      res.setHeader("Content-Type", "application/json");
      const responseCoding = n === 3 ? "gzip" : n === 6 ? "br" : "zstd";
      if (n === 3) res.setHeader("Cache-Control", "private, no-transform");
      res.setHeader("Content-Encoding", n === 3 ? "gzip, identity" : responseCoding);
      res.setHeader("ETag", '"old"');
      res.end(compress[responseCoding](data));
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
        const uploadPlan = probeUpload(1, url);
        const response = await forward(
          url,
          {
            method: "POST",
            body: json,
            headers: new Headers({
              "accept-encoding": ACCEPT_ENCODINGS,
              "content-type": "application/json",
            }),
            uploadPlan,
          },
          1,
          "test"
        );
        expect(response.status).toBe(status);
        expect(response.headers.has("content-encoding")).toBe(false);
        expect(response.headers.has("content-length")).toBe(false);
        expect(response.headers.has("etag")).toBe(false);
        if (n === 3) expect(takeDecodedResponse(response)).toStrictEqual({ original: undefined });
        expect(await response.json()).toEqual({ n });
        uploadPlan.confirmEncoding?.();
      }
      expect(seen.map((request) => request.coding)).toEqual([
        "zstd",
        "zstd",
        "br",
        "br",
        undefined,
        "br",
      ]);
      for (const request of seen) {
        expect(request.accept).toBe("zstd, br, gzip");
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

  it.each([
    ["zstd", ["zstd"]],
    ["deflate, identity;q=0", ["zstd"]],
    ["br, identity;q=0", ["zstd", "br"]],
    ["gzip, zstd;q=0.3", ["zstd"]],
    ["identity", ["zstd", null]],
  ] as const)("415 时仅尝试上游允许的替代格式 %s", async (accept, expected) => {
    const seen: Array<string | null> = [];
    const plan = probeUpload(1, `/configured/${accept}`);
    await sendWithUploadFallback(plan, async (coding) => {
      seen.push(coding);
      return new Response(null, { status: 415, headers: { "accept-encoding": accept } });
    });
    expect(seen).toEqual(expected);
  });

  it("固定长度要求直接回退明文，管理员可指定首选编码或禁用压缩", async () => {
    const send = vi.fn(
      async (coding: string | null) => new Response(null, { status: coding ? 411 : 200 })
    );
    const upload = probeUpload(1, "/length");
    await sendWithUploadFallback(upload, send);
    upload.confirmEncoding!();
    expect(send.mock.calls).toEqual([["zstd"], [null]]);
    expect(probeUpload(1, "/length").coding).toBeNull();
    const preferred = (value: string) =>
      probeUpload(1, "/configured", { "Content-Encoding": value }).coding;
    expect(preferred("gzip")).toBe("gzip");
    expect(preferred("BR")).toBe("br");
    expect(preferred("identity")).toBeNull();
    expect(preferred("{{header.x}}")).toBe("zstd");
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
