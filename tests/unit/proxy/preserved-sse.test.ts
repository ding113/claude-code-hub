// @vitest-environment node
import { PassThrough } from "node:stream";
import { gzipSync, zstdCompressSync } from "node:zlib";
import { describe, expect, it, vi } from "vitest";
import { PreservedSse, takeOriginal, transferOriginal } from "@/app/v1/_lib/proxy/preserved-sse";
import {
  type ContentCoding,
  withResponseCompression,
} from "@/app/v1/_lib/proxy/response-compression";
import { upstreamBody } from "@/app/v1/_lib/proxy/upstream-compression";
import { withEncodingTarget } from "../../../server-lib/response-encoding";

function incoming(coding: ContentCoding, limit = 65536) {
  const source = new PassThrough();
  const headers = new Headers({
    "content-type": "text/event-stream",
    "cache-control": "no-transform",
    "content-encoding": coding,
    etag: '"abc"',
  });
  const saved = new PreservedSse(coding, new Headers(headers), limit);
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
    const wrapped = transferOriginal(response, new Response(afterGate, response));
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

  it("首包受预算限制", async () => {
    const { source, response } = incoming("gzip", 32);
    source.end(gzipSync("data: prefix\n\n"));
    await expect(response.text()).rejects.toThrow();
  });
});
