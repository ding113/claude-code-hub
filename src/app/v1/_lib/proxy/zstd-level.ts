import { readFileSync } from "node:fs";
import { cpus } from "node:os";
import { detectRuntimeResources } from "../../../../../server-lib/multicore";

type CpuSample = { used: number; total: number };

// zstd 的 0 代表库默认值（通常为 3），高负载时从 1 直接降到 -1。
export function levelForCpu(load: number): number {
  if (load > 0.95) return -1;
  if (load > 0.85) return 1;
  if (load < 0.45) return 3;
  return 2;
}

function hostCpu(): CpuSample {
  let used = 0;
  let idle = 0;
  for (const { times } of cpus()) {
    used += times.user + times.nice + times.sys + times.irq;
    idle += times.idle;
  }
  return { used, total: used + idle };
}

function cpuReader(): () => CpuSample {
  if (process.platform === "linux") {
    const { cpuQuota, cpusetCpu } = detectRuntimeResources();
    // 有配额的容器按整个 cgroup 的耗时计算，包含 Go 网关和所有 Node worker。
    if (cpuQuota !== null) {
      const cores = Math.min(cpuQuota, cpusetCpu ?? Infinity);
      for (const file of [
        "/sys/fs/cgroup/cpu.stat",
        "/sys/fs/cgroup/cpuacct/cpuacct.usage",
        "/sys/fs/cgroup/cpu,cpuacct/cpuacct.usage",
        "/sys/fs/cgroup/cpuacct.usage",
      ]) {
        const read = () => {
          // cgroup 是运行时挂载点，避免构建器为动态路径把整个项目打进镜像。
          const value = readFileSync(/*turbopackIgnore: true*/ file, "utf8");
          const used = file.endsWith(".stat")
            ? Number(/^usage_usec\s+(\d+)/m.exec(value)?.[1])
            : Number(value) / 1000;
          return { used, total: performance.now() * 1000 * cores };
        };
        try {
          if (Number.isFinite(read().used)) return read;
        } catch {
          // 按 v2、v1 的挂载方式依次查找，均不可用时读取宿主机。
        }
      }
    }
  }
  return hostCpu;
}

// 仅在有 zstd 流量时采样。首次调用和空闲后从 2 级开始，热路径只读写内存。
export function createLevelSelector(makeReader = cpuReader) {
  let level = 2;
  let running = false;
  let active = false;
  let read: (() => CpuSample) | undefined;
  let previous: CpuSample | undefined;

  function sample() {
    if (!active) {
      running = false;
      previous = undefined;
      level = 2;
      return;
    }
    active = false;
    try {
      read ??= makeReader();
      const current = read();
      if (previous && current.total > previous.total && current.used >= previous.used) {
        level = levelForCpu((current.used - previous.used) / (current.total - previous.total));
      } else {
        level = 2;
      }
      previous = current;
    } catch {
      previous = undefined;
      level = 2;
    }
    setTimeout(sample, 1000).unref();
  }

  return () => {
    active = true;
    if (!running) {
      running = true;
      setImmediate(sample).unref();
    }
    return level;
  };
}

export const zstdLevel = createLevelSelector();
