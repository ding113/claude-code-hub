// @vitest-environment node
import { mkdtempSync, rmSync } from "node:fs";
import { createServer, get } from "node:http";
import { createRequire } from "node:module";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { Readable } from "node:stream";
import { afterAll, beforeAll, describe, expect, it, vi } from "vitest";
import { createDemandDrivenResponsePump } from "@/app/v1/_lib/proxy/demand-driven-response-pump";
import {
  bodyReference,
  callRoutingCore,
  type CoreBody,
  expandBody,
  forwardWithCore,
  gateResponse,
  handoffStream,
  isControlHeader,
  isCoreStream,
  rejectCoreStream,
  originalBody,
  routingResult,
  snapshotBody,
} from "@/app/v1/_lib/proxy/routing-core";
import type { ProxyRequestPayload } from "@/app/v1/_lib/proxy/session";
import { getMemoryGovernor, isLocalCapacityError, LocalCapacityError } from "@/lib/memory/governor";
import { redactRequestBody, REDACTED_SNAPSHOT_PATHS } from "@/lib/utils/message-redaction";

const dir = mkdtempSync(join(tmpdir(), "cch-test-"));
const socket = join(dir, "core");
const original = {
  model: "old",
  input: [{ role: "user", content: "secret" }],
  stream: true,
  store: false,
};
const core: CoreBody = {
  id: "body",
  keys: ["model", "input", "store", "stream"],
  bytes: 200000,
  wireBytes: 5,
  messagesLength: 1,
  messagesHash: "123",
  codexHash: "456",
  probe: false,
  warmup: false,
  compaction: false,
  fingerprint: null,
  artifact: { ...original, input: [{ role: "user", content: "" }] },
};
let waitResponseClosed: Promise<void> = Promise.resolve();
const blocked = Promise.withResolvers<void>();
const parked = new Map<string, import("node:http").ServerResponse>();
const server = createServer(async (req, res) => {
  const chunks = [];
  for await (const chunk of req) chunks.push(chunk);
  const wire = Buffer.concat(chunks);
  const size = Number(req.headers["x-cch-metadata-bytes"]);
  const data = JSON.parse(wire.subarray(0, size).toString());
  if (data.id === "missing") {
    res.writeHead(404).end();
  } else if (req.url === "/body" && data.id === "denied") {
    waitResponseClosed = new Promise((resolve) => res.once("close", resolve));
    res.writeHead(200, { "content-length": 8 * 1024 * 1024 });
    res.write(Buffer.alloc(256 * 1024));
  } else if (req.url === "/body") {
    res.setHeader("x-cch-wire-bytes", "37");
    res.end(JSON.stringify(original));
  } else if (req.url === "/read") {
    if (data.id === "blocked") {
      blocked.resolve();
      return;
    }
    if (data.id === "eof") res.writeHead(204).end();
    else if (data.id === "no-space") res.writeHead(429).end();
    else if (data.id === "upstream") res.writeHead(502).end();
    else res.end("prefix");
  } else if (req.url === "/park") {
    parked.set(data.id, res);
    res.once("close", () => parked.delete(data.id));
    res.writeHead(200, { "x-cch-routing-stream": data.id });
    res.flushHeaders();
  } else if (req.url === "/detach") {
    parked.get(data.id)?.end("prefix and final usage");
    res.writeHead(204).end();
  } else if (req.url === "/stream") {
    res.writeHead(200, { "x-cch-routing-stream": data.id, trailer: "x-cch-routing-audit" });
    res.flushHeaders();
    res.write("prefix");
    res.addTrailers({ "x-cch-routing-audit": "fixed" });
    res.end("tail");
  } else if (data.url === "http://unit.invalid/wait") {
    waitResponseClosed = new Promise((resolve) => res.once("close", resolve));
    res.writeHead(200);
    res.flushHeaders();
    const interval = setInterval(() => res.write("pending"), 10);
    res.once("close", () => clearInterval(interval));
  } else if (data.url === "http://transport-error") {
    res.writeHead(502, { "x-cch-routing-transport-error": "UND_ERR_SOCKET" }).end();
  } else res.end(JSON.stringify({ data, body: wire.subarray(size).toString() }));
});
beforeAll(async () => {
  vi.stubEnv("CCH_ROUTING_SOCKET", socket);
  await new Promise<void>((resolve) => server.listen(socket, resolve));
});
afterAll(async () => {
  await new Promise<void>((resolve) => server.close(() => resolve()));
  rmSync(dir, { recursive: true, force: true });
  vi.unstubAllEnvs();
});
describe("routing control socket", () => {
  it("keeps original prompt, replay edits, redacted artifacts and outbound bytes separate", async () => {
    const message = { model: "redirect", input: [], stream: true };
    expect(bodyReference(core, message)).toEqual({
      id: "body",
      replace: { model: "redirect", stream: true },
      delete: ["store"],
    });
    const artifact = snapshotBody(core, message);
    expect(redactRequestBody(artifact)).toEqual(
      redactRequestBody({ ...original, model: "redirect", store: undefined })
    );
    expect(snapshotBody(undefined, message)).toBe(message);
    expect(core.artifact?.model).toBe("old");
    const payload: ProxyRequestPayload = { message, model: "redirect", log: "", coreBody: core };
    await expandBody(payload);
    expect(payload.coreBody).toBeUndefined();
    expect(payload.message).toEqual({ model: "redirect", stream: true, input: original.input });
    expect(JSON.parse(new TextDecoder().decode(payload.buffer))).toEqual(original);
    await expandBody(payload);
  });
  it("releases a blocked Go writer if admission fails before reading the reference", async () => {
    const admission = vi
      .spyOn(getMemoryGovernor(), "acquire")
      .mockRejectedValueOnce(new LocalCapacityError());
    const payload: ProxyRequestPayload = {
      message: { model: "old" },
      model: "old",
      log: "",
      coreBody: { ...core, id: "denied" },
    };
    try {
      await expect(expandBody(payload)).rejects.toBeInstanceOf(LocalCapacityError);
      await waitResponseClosed;
      expect(payload.coreBody?.id).toBe("denied");
    } finally {
      admission.mockRestore();
    }
  });

  it("keeps the compressed wire size separate from the decoded allocation", async () => {
    const loaded = await originalBody("body");
    try {
      expect(loaded.originalByteLength).toBe(37);
      expect(loaded.buffer.byteLength).toBe(Buffer.byteLength(JSON.stringify(original)));
    } finally {
      loaded.lease.release();
    }
  });
  it("only elides paths that the session writer always redacts", () => {
    for (const path of REDACTED_SNAPSHOT_PATHS) {
      const nested = (text: string) =>
        path
          .split(".")
          .reduceRight<unknown>((value, key) => (key === "*" ? [value] : { [key]: value }), text);
      expect(redactRequestBody(nested("")), path).toEqual(redactRequestBody(nested("secret")));
    }
  });
  it("frames Unicode byte lengths, typed array slices, and references", async () => {
    for (const data of ["é", new Uint8Array([65, 66]).subarray(1), new Uint8Array([65]).buffer]) {
      const reply = await forwardWithCore(
        "https://unit.invalid",
        { method: "POST", body: data },
        { "x-title": "é" },
        true
      );
      const result = JSON.parse(
        await new Response(Readable.toWeb(reply.body) as ReadableStream<Uint8Array>).text()
      );
      expect(result.body).toBe(
        typeof data === "string" ? data : data instanceof ArrayBuffer ? "A" : "B"
      );
      expect(result.data.http2).toBe(true);
    }
    const reply = await forwardWithCore(
      "https://unit.invalid",
      { body: '{"model":"after","input":[]}' },
      {},
      false,
      core
    );
    const result = JSON.parse(
      await new Response(Readable.toWeb(reply.body) as ReadableStream<Uint8Array>).text()
    );
    expect(result.data.body.replace).toEqual({ model: "after" });
    expect(result.body).toBe("");
    expect(await routingResult("/rank", { id: "ok" })).toEqual({ data: { id: "ok" }, body: "" });
  });
  it("keeps Gemini field names while applying edits to the referenced body", async () => {
    const reply = await forwardWithCore(
      "https://unit.invalid",
      { body: '{"contents":[],"tools":[{"googleSearch":{}}]}', preserveUnderscores: true },
      {},
      false,
      { ...core, keys: ["contents", "tools"] }
    );
    const result = JSON.parse(
      await new Response(Readable.toWeb(reply.body) as ReadableStream<Uint8Array>).text()
    );
    expect(result.data.body).toEqual({
      id: "body",
      preserveUnderscores: true,
      replace: { tools: [{ googleSearch: {} }] },
      delete: [],
    });
    expect(result.body).toBe("");
  });
  it("propagates transport and control errors without retry", async () => {
    await expect(routingResult("/rank", { id: "missing" })).rejects.toThrow("404");
    await expect(originalBody("missing")).rejects.toThrow("no longer available");
    await expect(forwardWithCore("http://transport-error", {}, {}, false)).rejects.toMatchObject({
      code: "UND_ERR_SOCKET",
    });
    await expect(
      forwardWithCore("https://unit.invalid", { body: new FormData() }, {}, false)
    ).rejects.toThrow("Unsupported");
    await expect(callRoutingCore("/rank", {}, AbortSignal.abort())).rejects.toMatchObject({
      name: "AbortError",
    });
  });
  it("cancels a pending SSE attempt when the transport signal fires", async () => {
    const transport = new AbortController();
    const response = await forwardWithCore(
      "http://unit.invalid/wait",
      { signal: transport.signal },
      {},
      false,
      undefined,
      false,
      { owner: "request", format: "claude", fixer: null, idleTimeoutMs: 60_000 }
    );
    transport.abort();
    await expect(
      new Response(Readable.toWeb(response.body) as ReadableStream<Uint8Array>).text()
    ).rejects.toThrow();
    await waitResponseClosed;
  });
  it("closes the parked attempt on a client abort during a blocked prefix read", async () => {
    const raw = await callRoutingCore("/park", { id: "blocked" });
    const client = new AbortController();
    const response = gateResponse(raw, { status: 200 }, undefined, client.signal);
    if (!response?.body) throw new Error("missing body");
    const pending = response.body.getReader().read();
    await blocked.promise;
    client.abort();
    await expect(pending).rejects.toMatchObject({ name: "AbortError" });
    expect(raw.destroyed).toBe(true);
    await vi.waitFor(() => expect(parked.has("blocked")).toBe(false));
  });
  it.each(["before", "after"])(
    "starts metering if the client leaves %s handoff without a public reader",
    async (when) => {
      const raw = await callRoutingCore("/park", { id: when });
      const client = new AbortController();
      const response = gateResponse(raw, { status: 200 }, undefined, client.signal);
      if (!response?.body) throw new Error("missing body");
      const gate = response.body.getReader();
      expect((await gate.read()).done).toBe(false);
      gate.releaseLock();
      if (when === "before") client.abort();
      const metered: string[] = [];
      const marker = await handoffStream(
        response,
        async (source) => {
          source.on("data", (data) => metered.push(data.toString()));
          return new Response(Readable.toWeb(source) as ReadableStream<Uint8Array>);
        },
        vi.fn()
      );
      if (when === "after") client.abort();
      await marker.arrayBuffer();
      expect(metered.join("")).toBe("prefix and final usage");
    }
  );
  it("reads a prefix on demand and consumes a single-use stream separately from the client", async () => {
    const raw = await callRoutingCore("/stream", { id: "live" });
    const response = gateResponse(raw, { status: 200 });
    if (!response?.body) throw new Error("missing body");
    const gate = response.body.getReader();
    expect(new TextDecoder().decode((await gate.read()).value)).toBe("prefix");
    gate.releaseLock();
    expect(isCoreStream(response)).toBe(true);
    let bytes = "";
    const audit = vi.fn();
    const marker = await handoffStream(
      response,
      async (source) =>
        new Response(
          (Readable.toWeb(source) as ReadableStream<Uint8Array>).pipeThrough(
            new TransformStream({
              transform(chunk, controller) {
                bytes += new TextDecoder().decode(chunk);
                controller.enqueue(chunk);
              },
            })
          )
        ),
      audit
    );
    expect(marker.headers.get("x-cch-routing-stream")).toBe("live");
    expect(isControlHeader("x-cch-routing-stream")).toBe(true);
    expect(isControlHeader("content-type")).toBe(false);
    expect(new Uint8Array(await marker.arrayBuffer())).toEqual(new Uint8Array([1]));
    expect(bytes).toBe("prefixtail");
    expect(audit).toHaveBeenCalledWith("fixed");
    expect(isCoreStream(response)).toBe(false);
    await expect(handoffStream(response, vi.fn(), audit)).rejects.toThrow("not owned");
  });
  it("keeps Next from compressing the handoff marker", async () => {
    const compression = createRequire(import.meta.url)("next/dist/compiled/compression");
    const raw = await callRoutingCore("/stream", { id: "live" });
    const response = gateResponse(raw, { status: 200 });
    if (!response) throw new Error("not parked");
    const marker = await handoffStream(
      response,
      async (source) =>
        new Response(Readable.toWeb(source) as ReadableStream<Uint8Array>, {
          headers: { "content-type": "text/event-stream", "cache-control": "no-cache" },
        }),
      vi.fn(),
      new Request("http://local/", { headers: { "accept-encoding": "zstd, gzip" } })
    );
    expect(marker.headers.get("x-cch-routing-encoding")).toBe("zstd;level=2");
    expect(isControlHeader("x-cch-routing-encoding")).toBe(true);
    expect(isControlHeader("x-cch-routing-upstream-encoding")).toBe(true);
    expect(marker.headers.get("vary")).toBe("Accept-Encoding");
    const body = Buffer.from(await marker.arrayBuffer());
    const compress = compression();
    const web = createServer((req, res) =>
      compress(req, res, () => {
        res.writeHead(marker.status, Object.fromEntries(marker.headers));
        res.write(body);
        res.end();
      })
    );
    await new Promise<void>((resolve) => web.listen(0, "127.0.0.1", resolve));
    const { port } = web.address() as import("node:net").AddressInfo;
    const headers = await new Promise<import("node:http").IncomingHttpHeaders>(
      (resolve, reject) => {
        get({ port, host: "127.0.0.1", headers: { "accept-encoding": "gzip" } }, (res) => {
          res.resume();
          res.on("end", () => resolve(res.headers));
        }).on("error", reject);
      }
    );
    await new Promise((resolve) => web.close(resolve));
    expect(headers["content-encoding"]).toBeUndefined();
    expect(headers["cache-control"]).toBe("no-cache, no-transform");
  });
  it("does not duplicate no-transform when upstream cache-control already includes it", async () => {
    const raw = await callRoutingCore("/stream", { id: "dedup" });
    const response = gateResponse(raw, { status: 200 });
    if (!response) throw new Error("not parked");
    const marker = await handoffStream(
      response,
      async (source) =>
        new Response(Readable.toWeb(source) as ReadableStream<Uint8Array>, {
          headers: {
            "content-type": "text/event-stream",
            "cache-control": "no-cache, no-transform",
          },
        }),
      vi.fn(),
      new Request("http://local/", { headers: { "accept-encoding": "zstd" } })
    );
    expect(marker.headers.has("x-cch-routing-encoding")).toBe(false);
    expect(marker.headers.get("cache-control")).toBe("no-cache, no-transform");
    await marker.arrayBuffer();
  });
  it("客户端拒绝直发编码时，首包和尾部用量仍交给计量分支", async () => {
    const raw = await callRoutingCore("/park", { id: "rejected-encoding" });
    raw.headers["x-cch-routing-encoding"] = "zstd";
    const response = gateResponse(raw, { status: 200 });
    if (!response?.body) throw new Error("not parked");
    const gate = response.body.getReader();
    expect((await gate.read()).done).toBe(false);
    gate.releaseLock();
    const metered: string[] = [];
    const pump = createDemandDrivenResponsePump({
      source: Readable.toWeb(raw) as ReadableStream<Uint8Array>,
      onChunk: (chunk) => metered.push(new TextDecoder().decode(chunk)),
    });
    const result = await handoffStream(
      response,
      async () => new Response(pump.stream),
      vi.fn(),
      new Request("http://local/", { headers: { "accept-encoding": "gzip" } })
    );
    expect(result.status).toBe(406);
    await pump.completion;
    expect(metered.join("")).toBe("prefix and final usage");
  });
  it.each([
    ["zstd", "zstd, identity;q=0"],
    ["zstd", "gzip"],
    ["br", "br, identity;q=0"],
    ["br", "gzip"],
  ])("禁止转换的 %s 直发流按客户端能力处理 %s", async (coding, accept) => {
    const raw = await callRoutingCore("/stream", { id: "original" });
    raw.headers["x-cch-routing-encoding"] = coding;
    const response = gateResponse(raw, { status: 200 });
    if (!response) throw new Error("not parked");
    const marker = await handoffStream(
      response,
      async (source) =>
        new Response(Readable.toWeb(source) as ReadableStream<Uint8Array>, {
          headers: { "content-type": "text/event-stream", "cache-control": "no-transform" },
        }),
      vi.fn(),
      new Request("http://local/", { headers: { "accept-encoding": accept } })
    );
    if (accept === "gzip") {
      expect(marker.status).toBe(406);
      // 先归还直发流给计量分支，待取消传播后再关闭控制连接。
      await vi.waitFor(() => expect(raw.destroyed).toBe(true));
    } else {
      expect(marker.headers.get("x-cch-routing-encoding")).toBe(coding);
      await marker.arrayBuffer();
    }
  });
  it.each(["no-cache, x-no-transform", 'no-cache, ext="no-transform"'])(
    "still appends no-transform when cache-control only contains %s",
    async (cacheControl) => {
      const raw = await callRoutingCore("/stream", { id: "ext-directive" });
      const response = gateResponse(raw, { status: 200 });
      if (!response) throw new Error("not parked");
      const marker = await handoffStream(
        response,
        async (source) =>
          new Response(Readable.toWeb(source) as ReadableStream<Uint8Array>, {
            headers: {
              "content-type": "text/event-stream",
              "cache-control": cacheControl,
            },
          }),
        vi.fn()
      );
      expect(marker.headers.get("cache-control")).toBe(`${cacheControl}, no-transform`);
      await marker.arrayBuffer();
    }
  );
  it.each(["no-space", "upstream"])("distinguishes gate failures from %s", async (id) => {
    const source = await callRoutingCore("/park", { id });
    const response = gateResponse(source, {});
    if (!response) throw new Error("not parked");
    const error = await response.text().catch((cause: unknown) => cause);
    expect(error).toBeInstanceOf(Error);
    expect(isLocalCapacityError(error)).toBe(id === "no-space");
    expect(source.destroyed).toBe(true);
  });
  it("releases a rejected parked stream even after prefix EOF", async () => {
    const raw = await callRoutingCore("/park", { id: "eof" });
    const response = gateResponse(raw, {});
    if (!response) throw new Error("not parked");
    expect(await response.text()).toBe("");
    expect(raw.destroyed).toBe(false);
    rejectCoreStream(response);
    expect(raw.destroyed).toBe(true);
    expect(isCoreStream(response)).toBe(false);
  });
  it("handles a closed gate, a rejected stream and a normal response", async () => {
    const plain = await callRoutingCore("/rank", {});
    expect(gateResponse(plain, {})).toBeNull();
    plain.resume();
    const closed = await callRoutingCore("/stream", { id: "eof" });
    expect(await gateResponse(closed, {})?.text()).toBe("");
    closed.destroy();
    const broken = await callRoutingCore("/stream", { id: "live" });
    const response = gateResponse(broken, {});
    if (!response) throw new Error("not parked");
    await expect(
      handoffStream(
        response,
        async () => {
          throw new Error("rejected");
        },
        vi.fn()
      )
    ).rejects.toThrow("rejected");
    expect(broken.destroyed).toBe(true);
  });
});
