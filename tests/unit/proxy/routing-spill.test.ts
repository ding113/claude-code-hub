// @vitest-environment node
import { mkdir, mkdtemp, readdir, rm } from "node:fs/promises";
import { createServer } from "node:http";
import path from "node:path";
import { tmpdir } from "node:os";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ByteStore } from "@/lib/body-store/byte-store";
import { SpillReservation } from "@/lib/body-store/spill-reservation";
import { LocalCapacityError } from "@/lib/memory/governor";

describe("gateway spill reservations", () => {
  const amounts: number[] = [];
  const listener = createServer((request, response) => {
    if (request.url !== "/spill") throw Error("unexpected RPC");
    request.setEncoding("ascii");
    request.on("data", (data: string) => {
      amounts.push(Number(data));
      switch (Number(data)) {
        case 1:
          response.writeHead(503).end();
          break;
        case 2:
          request.destroy();
          break;
        case 3:
          break;
        default:
          response.write(Number(data) > 20 ? "0\n" : "20\n");
      }
    });
  });
  let socket: string;
  let directory: string;
  beforeEach(async () => {
    amounts.length = 0;
    const root = path.join(process.cwd(), "tmp");
    await mkdir(root, { recursive: true });
    directory = await mkdtemp(path.join(root, "routing-spill-"));
    socket = path.join(await mkdtemp(path.join(tmpdir(), "cch-spill-")), "core");
    await new Promise<void>((resolve) => listener.listen(socket, resolve));
    vi.stubEnv("CCH_ROUTING_SOCKET", socket);
  });
  afterEach(async () => {
    listener.closeAllConnections();
    await new Promise<void>((resolve) => listener.close(() => resolve()));
    vi.unstubAllEnvs();
    await rm(directory, { recursive: true, force: true });
    await rm(path.dirname(socket), { recursive: true, force: true });
  });
  it("unlinks before writing, reuses each grant, and fails on exhaustion", async () => {
    const store = new ByteStore(
      { tryGrow: () => false, shrinkTo: vi.fn() },
      { hotBytes: 0, directory }
    );
    try {
      await store.append(new Uint8Array(10).fill(3));
      await store.append(new Uint8Array(10).fill(5));
      expect(amounts).toEqual([10]);
      const [file] = await readdir(directory);
      expect(await readdir(path.join(directory, file))).toEqual([]);
      expect(new Uint8Array(await store.arrayBuffer())).toEqual(
        new Uint8Array(20).fill(3).fill(5, 10)
      );
      await expect(store.append(new Uint8Array(1))).rejects.toBeInstanceOf(LocalCapacityError);
      expect(amounts).toEqual([10, 21]);
    } finally {
      await store.dispose();
    }
    expect(await readdir(directory)).toEqual([]);
  });
  it.each([1, 2, 3])(
    "reports local capacity on rejection, disconnect or timeout (%i)",
    async (n) => {
      const reservation = new SpillReservation(socket, n === 3 ? 40 : 2000);
      await expect(reservation.reserve(n)).rejects.toBeInstanceOf(LocalCapacityError);
      reservation.close();
      await expect(reservation.reserve(n)).rejects.toBeInstanceOf(LocalCapacityError);
    }
  );
});
