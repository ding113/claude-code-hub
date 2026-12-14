// @vitest-environment node
import { spawnSync } from "node:child_process";
import { copyFileSync, mkdirSync, mkdtempSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { expect, it } from "vitest";

it.skipIf(process.platform === "win32")(
  "starts Go with the same Next environment as the Node launcher",
  () => {
    const root = mkdtempSync(join(tmpdir(), "cch-gateway-launch-"));
    try {
      mkdirSync(join(root, "scripts"));
      mkdirSync(join(root, ".next"));
      copyFileSync("cluster.js", join(root, "cluster.js"));
      copyFileSync("scripts/start-gateway.cjs", join(root, "scripts/start-gateway.cjs"));
      for (const dir of ["server-lib", "node_modules"]) {
        symlinkSync(join(process.cwd(), dir), join(root, dir), "dir");
      }
      writeFileSync(join(root, ".env.production"), "PORT=23901\n");
      writeFileSync(join(root, ".env.production.local"), "PORT=23902\n");
      writeFileSync(
        join(root, ".next/cch-gateway"),
        '#!/bin/sh\nprintf "%s %s %s" "$PORT" "$1" "$2"\n',
        { mode: 0o700 }
      );
      for (const port of [undefined, "23903"]) {
        const result = spawnSync(process.execPath, ["scripts/start-gateway.cjs"], {
          cwd: root,
          encoding: "utf8",
          env: { NODE_ENV: "production", PORT: port, PATH: process.env.PATH },
        });
        expect(result.status, result.stderr).toBe(0);
        expect(result.stdout).toContain(
          `${port ?? "23902"} ${process.execPath} ${join(root, "cluster.js")}`
        );
      }
    } finally {
      rmSync(root, { recursive: true, force: true });
    }
  }
);
