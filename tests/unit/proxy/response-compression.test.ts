// @vitest-environment node
import { Readable } from "node:stream";
import {
  brotliDecompressSync,
  createBrotliDecompress,
  createGunzip,
  createZstdDecompress,
  gunzipSync,
  zstdDecompressSync,
} from "node:zlib";
import { describe, expect, it, vi } from "vitest";
import {
  canEncodeUpload,
  encodingPreferences,
  upstreamAcceptEncoding,
  withResponseCompression as wrap,
} from "@/app/v1/_lib/proxy/response-compression";
import { withEncodingTarget } from "../../../server-lib/response-encoding";

function withResponseCompression(handle: () => Response) {
  const route = wrap(handle);
  return async (req: Request): Promise<Response> => {
    const target = { req: { headers: {} }, setHeader: vi.fn() };
    const result: Response = await withEncodingTarget(target, () => route(req));
    const coding = result.headers.get("content-encoding");
    if (coding === "gzip" || coding === "zstd" || coding === "br") {
      expect(target.setHeader).toHaveBeenCalledWith("Content-Encoding", coding);
    }
    return result;
  };
}

function request(accept: string, extra?: Record<string, string>) {
  return new Request("https://proxy.example/v1/responses", {
    method: "POST",
    headers: { "accept-encoding": accept, "content-type": "application/json", ...extra },
  });
}

describe("上游响应编码协商", () => {
  it.each([
    [null, "zstd, br;q=0.9, gzip;q=0.8"],
    ["gzip, br, zstd", "zstd, br;q=0.9, gzip;q=0.8"],
    ["zstd, br, gzip;q=0.99", "zstd, br;q=0.991, gzip;q=0.99"],
    ["br;q=0, gzip, zstd", "zstd, gzip;q=0.8"],
    ["zstd,gzip", "zstd, gzip;q=0.8"],
    ["gzip, zstd, identity;q=0", "zstd, gzip;q=0.8, identity;q=0.001"],
    ["*;q=0.5", "zstd;q=0.5, br;q=0.45, gzip;q=0.4"],
    ["zstd, gzip, identity;q=0.9", "zstd, gzip;q=0.901, identity;q=0.9"],
    ["gzip;q=0.001, zstd;q=0.001", "zstd;q=0.001, gzip;q=0.001"],
    ["", "identity"],
    ["identity", "identity"],
    ["gzip, deflate, br", "br, gzip;q=0.8"],
    ["zstd", "zstd"],
    ["x-gzip", "gzip"],
    ["gzip, zstd;q=0.8", "zstd;q=0.8, gzip"],
    ["zstd;q=0, *;q=0.4", "br;q=0.4, gzip;q=0.32"],
    ["gzip;q=0.4, identity;q=1", "gzip;q=0.4, identity"],
    ["zstd, gzip;q=0.5, identity;q=0", "zstd, gzip;q=0.5, identity;q=0.001"],
    ["gzip;q=0.002, zstd;q=0.001, *;q=0", "zstd;q=0.002, gzip;q=0.003, identity;q=0.001"],
    ["br", "br"],
    ["deflate", "identity"],
    ["*;q=0", "identity;q=0"],
  ])("按客户端偏好协商压缩格式，等权时优先 zstd %s", (accept, expected) => {
    const headers = new Headers();
    if (accept !== null) headers.set("accept-encoding", accept);
    expect(upstreamAcceptEncoding("POST", headers)).toBe(expected);
  });

  it.each([
    ["HEAD", {}],
    ["GET", { range: "bytes=0-1" }],
    ["POST", { "cache-control": "private, NO-TRANSFORM" }],
  ])("保留 %s 请求的原始表示约束", (method, extra) => {
    const headers = new Headers({ "accept-encoding": "zstd, gzip", ...extra });
    expect(upstreamAcceptEncoding(method, headers)).toBe("identity");
  });
});

describe("下行压缩", () => {
  it("没有原生响应时由 Next 处理，避免返回缺少编码头的二进制正文", async () => {
    const zstdOnly = request("zstd, identity;q=0");
    expect(upstreamAcceptEncoding(zstdOnly.method, zstdOnly.headers)).toBe("zstd, identity;q=0");
    const result = await wrap(() => Response.json({ ok: true }))(request("zstd"));
    expect(result.headers.has("content-encoding")).toBe(false);
    expect(await result.json()).toEqual({ ok: true });
    const delegated = await wrap(() => Response.json({ text: "x".repeat(2048) }))(
      request("gzip, identity;q=0")
    );
    expect(delegated.status).toBe(200);
    expect(delegated.headers.has("content-encoding")).toBe(false);
    expect(await delegated.json()).toEqual({ text: "x".repeat(2048) });
    const transcript = await wrap(() => new Response("x".repeat(2048)))(
      request("gzip, identity;q=0")
    );
    expect(transcript.status).toBe(200);
    expect(await transcript.text()).toBe("x".repeat(2048));
  });

  it.each([
    [null, null],
    ["", null],
    ["gzip, ZSTD", "zstd"],
    ["x-gzip", "gzip"],
    ["gzip, zstd;q=0.8", "gzip"],
    ["zstd;q=0, *;q=0.4", "br"],
    ["br, gzip, zstd", "zstd"],
    ["gzip, BR, zstd;q=0.8", "br"],
    ["gzip, br;q=0.2", "gzip"],
    ["gzip;q=0, *;q=0", null],
    ["gzip;q=0.4, identity;q=1", null],
    ["zstd;q=bad, br", "br"],
    ["zstd;q=0, gzip;q=0", null],
  ])("遵守权重和通配符 %s", (value, expected) => {
    expect(encodingPreferences(value).coding).toBe(expected);
  });

  it.each(["deflate, identity;q=0", "*;q=0"])("无共同编码时提前返回 406 %s", async (value) => {
    const handle = vi.fn();
    expect((await wrap(handle)(request(value))).status).toBe(406);
    expect(handle).not.toHaveBeenCalled();
  });

  it("响应禁止转换且客户端排除明文时释放原始流并返回 406", async () => {
    const cancel = vi.fn();
    const response = await withResponseCompression(
      () =>
        new Response(new ReadableStream({ cancel }), {
          headers: { "content-type": "application/json", "cache-control": "no-transform" },
        })
    )(request("gzip, identity;q=0"));
    expect(response.status).toBe(406);
    expect(response.headers.get("access-control-allow-origin")).toBe("*");
    expect(cancel).toHaveBeenCalledOnce();
  });

  it.each(["Content-Digest", "Repr-Digest", "Digest", "Content-MD5"])(
    "保留 %s 对应的上传字节",
    (name) => {
      expect(canEncodeUpload(new Headers({ [name]: "digest" }))).toBe(false);
    }
  );

  it.each([
    ["zstd", zstdDecompressSync],
    ["br", brotliDecompressSync],
    ["gzip", gunzipSync],
  ] as const)("为 JSON 协商 %s 并清理失效的实体头", async (coding, decode) => {
    const handle = withResponseCompression(() =>
      Response.json(
        { text: "测试" },
        {
          headers: {
            vary: "Origin",
            "content-length": "8",
            etag: '"old"',
            "content-digest": "old",
          },
        }
      )
    );
    const response = await handle(request(coding));
    expect(response.headers.get("content-encoding")).toBe(coding);
    expect(response.headers.get("vary")).toBe("Origin, Accept-Encoding");
    expect(response.headers.get("accept-encoding")).toBe("zstd, br, gzip");
    for (const key of ["content-length", "etag", "content-digest"]) {
      expect(response.headers.has(key)).toBe(false);
    }
    expect(JSON.parse(decode(await response.bytes()).toString())).toEqual({ text: "测试" });
  });

  it.each([
    ["gzip, identity;q=0", "gzip", gunzipSync],
    ["zstd, identity;q=0", "zstd", zstdDecompressSync],
    ["br, *;q=0", "br", brotliDecompressSync],
  ] as const)("上游只提供明文时仍能满足客户端 %s", async (accept, coding, decode) => {
    const req = request(accept);
    const response = await withResponseCompression(() => {
      const offer = upstreamAcceptEncoding(req.method, req.headers);
      if (!encodingPreferences(offer).identity) return new Response(null, { status: 406 });
      return Response.json({ ok: true }, { headers: { "content-encoding": "Identity" } });
    })(req);
    expect(response.status).toBe(200);
    expect(response.headers.get("content-encoding")).toBe(coding);
    expect(JSON.parse(decode(await response.bytes()).toString())).toEqual({ ok: true });
  });

  it("未声明解码能力时不按客户端名称强制编码", async () => {
    const response = await withResponseCompression(() => Response.json({ ok: true }))(
      new Request("https://proxy.example", { headers: { "user-agent": "codex_cli_rs/0.180.0" } })
    );
    expect(response.headers.get("content-encoding")).toBeNull();
    expect(response.headers.get("vary")).toBe("Accept-Encoding");
    expect(await response.json()).toEqual({ ok: true });
  });

  it.each([
    { requestHeaders: { range: "bytes=0-1" } },
    { requestHeaders: { "cache-control": "no-transform" } },
    { headers: { "cache-control": "private, NO-TRANSFORM" } },
    { headers: { "content-encoding": "br" } },
    { headers: { "content-type": "image/png" } },
    { status: 206 },
  ] as {
    requestHeaders?: Record<string, string>;
    headers?: Record<string, string>;
    status?: number;
  }[])("保留无需转换的响应 %o", async ({ requestHeaders, headers, status }) => {
    const response = await withResponseCompression(
      () =>
        new Response("ok", { headers: { "content-type": "application/json", ...headers }, status })
    )(request("zstd", requestHeaders));
    expect(response.headers.get("content-encoding")).toBe(headers?.["content-encoding"] ?? null);
    expect(await response.text()).toBe("ok");
  });

  it.each([
    ["zstd", createZstdDecompress],
    ["br", createBrotliDecompress],
    ["gzip", createGunzip],
  ] as const)("%s 逐条刷新 SSE，读到首条时上游仍然打开", async (coding, createDecoder) => {
    const encoder = new TextEncoder();
    const source = new TransformStream<Uint8Array, Uint8Array>();
    const writer = source.writable.getWriter();
    const response = await withResponseCompression(
      () =>
        new Response(source.readable, {
          headers: { "content-type": "text/event-stream; charset=utf-8" },
        })
    )(request(coding));
    const decoder = createDecoder();
    const decoded = Readable.fromWeb(
      response.body! as import("node:stream/web").ReadableStream
    ).pipe(decoder);
    const chunks = decoded[Symbol.asyncIterator]();
    await writer.write(encoder.encode("data: first\n\n"));
    expect((await chunks.next()).value.toString()).toBe("data: first\n\n");
    await writer.write(encoder.encode("data: last\n\n"));
    await writer.close();
    expect((await chunks.next()).value.toString()).toBe("data: last\n\n");
    expect((await chunks.next()).done).toBe(true);
  });

  it("客户端取消向源流传播", async () => {
    const cancel = vi.fn();
    const response = await withResponseCompression(
      () =>
        new Response(new ReadableStream({ cancel }), {
          headers: { "content-type": "text/event-stream" },
        })
    )(request("zstd"));
    await response.body?.cancel();
    await vi.waitFor(() => expect(cancel).toHaveBeenCalledTimes(1));
  });
});
