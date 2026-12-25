import { ByteStore, STORE_SCRATCH_BYTES } from "@/lib/body-store/byte-store";
import { getEnvConfig } from "@/lib/config/env.schema";
import { logger } from "@/lib/logger";
import { getMemoryGovernor, LocalCapacityError } from "@/lib/memory/governor";
import { attachRequestMemory } from "@/lib/memory/request-lifetime";
import { getCachedProxyRuntimeSettings } from "@/lib/system-settings/proxy-runtime";
import { inferUpstreamErrorStatusCodeFromText } from "@/lib/utils/upstream-error-detection";
import { BufferedByteChunks } from "../buffered-byte-chunks";
import { ProxyError } from "../errors";
import { classifyFrame, type FrameVerdict, type ProtocolFamily } from "./frame-classifier";
import type { StreamGatePrebufferBudget, StreamGatePrebufferLease } from "./prebuffer-budget";
import { ProbedSseFrames } from "./probed-sse-frames";
import { SseFrameBufferLimitError, SseFrameParser } from "./sse-frames";

/**
 * 流式内容门控（F1）：在向客户端透传前，按帧分类等待「首个有效内容 chunk」。
 *
 * - content 帧到达 -> 提交：返回已缓冲的前缀字节 + 原 reader，调用方拼接透传
 * - error / malformed 帧 -> precommit 失败：调用方抛错走现有供应商切换循环
 * - terminal 先于 content -> 空流失败；但 openai-responses 的干净完成（status=completed）
 *   视为成功响应直接提交，空回复是合法结果（见 isCleanResponsesCompletion）；
 *   anthropic 的 message_delta(stop_reason=refusal) 由分类器判为 content，请求级拒绝
 *   在 message_stop 之前即提交透传
 * - 流提前结束（无终止帧的 EOF）-> 空流失败
 * - neutral 帧入缓冲（请求回显帧不计入字节上限，见 isRequestEchoFrame）：
 *   - 超过 byte 上限 -> prebuffer_overflow 失败（内存保护，fail-closed）
 *   - 超过 event 上限 -> 放行：提交已缓冲前缀并交还 reader，不再等待内容帧
 *     （releasedBeforeContent=true）。帧数上限只约束「提交前扣住多少帧」，
 *     不代表供应商异常：长思考 / 工具调用较多的 Anthropic 流会在首个内容帧前
 *     连续输出大量小中性帧，把它判成失败会杀掉正常响应、计入熔断并切到同一上游。
 * - 读间隔超过 idleTimeoutMs -> idle_timeout 失败（调用方按静默超时归类）
 * - read 拒绝（首字节超时 abort / 客户端断开）-> 原样返回错误，由调用方按来源归类
 *
 * 客户端在提交前收到的字节数恒为 0：失败时整段前缀被丢弃。
 */

export type StreamGateFailureReason =
  | "gate_error"
  | "decode_error"
  | "empty_stream"
  | "prebuffer_overflow"
  | "idle_timeout";

/**
 * 门控 precommit 错误。流内 error 是 HTTP 200 body 合成的错误：明确的 4xx 状态应保留，
 * 让既有错误规则决定是否重试；无法确认是客户端错误时仍按 502 走供应商故障路径。
 * 熔断计入与否再由 isRequestScopedGateFailure() 区分。
 *
 * statusCode 是 CCH 本地合成的状态；上游真实 HTTP 状态单独保存在 upstreamStatusCode
 * 并写入错误体，避免日志里的 `returned 502` 被误读为上游真的返回了 502。
 */
export class StreamPrecommitError extends ProxyError {
  readonly gateReason: StreamGateFailureReason;
  readonly gateFamily: ProtocolFamily;
  /** 干净终止帧先于任何内容到达（区别于上游断流 / 空 body 的 EOF） */
  readonly terminalBeforeContent: boolean;
  /** 上游响应的真实 HTTP 状态（门控只作用于已成功建立的流式响应）；未知时为 null */
  readonly upstreamStatusCode: number | null;

  constructor(
    reason: StreamGateFailureReason,
    detail: {
      family: ProtocolFamily;
      providerId: number;
      providerName: string;
      frameData?: string;
      inferenceText?: string;
      framesSeen?: number;
      bufferedBytes?: number;
      echoExcludedBytes?: number;
      terminalBeforeContent?: boolean;
      upstreamStatusCode?: number;
    }
  ) {
    const message = `Stream content gate rejected upstream before first valid content (${reason})`;
    const inferred =
      reason === "gate_error" && detail.frameData
        ? inferUpstreamErrorStatusCodeFromText(detail.inferenceText ?? detail.frameData)
        : null;
    const inferredClientError =
      inferred && inferred.statusCode >= 400 && inferred.statusCode < 500 ? inferred : null;
    const statusCode = inferredClientError?.statusCode ?? 502;
    super(message, statusCode, {
      body: buildGateErrorBody(reason, detail),
      providerId: detail.providerId,
      providerName: detail.providerName,
      ...(reason === "gate_error"
        ? {
            statusCodeInferred: inferredClientError !== null,
            statusCodeInferenceMatcherId: inferredClientError?.matcherId,
          }
        : {}),
    });
    this.name = "StreamPrecommitError";
    this.gateReason = reason;
    this.gateFamily = detail.family;
    this.terminalBeforeContent = detail.terminalBeforeContent === true;
    this.upstreamStatusCode = detail.upstreamStatusCode ?? null;
  }
}

/**
 * 请求作用域的门控失败：不是供应商健康信号，不应计入熔断器。
 *
 * 仅限 `openai-responses` 家族的 `empty_stream`。该家族下上游会返回语法完整、语义为空
 * 的响应：`response.output_text.done` 带 `text: ""`、`response.output_item.done` 带
 * `content[0].text: ""`、`response.completed` 带 `output: []`。所有帧按 isNonEmptyValue
 * 判定均非内容，terminal 先于 content 到达即空流。这种空是请求内容决定的（同一 body 在
 * 任何供应商、任何账号上都复现），记成供应商失败会让一个「毒性请求」在客户端重试放大下
 * 打开健康供应商的熔断器。仍然 failover（客户端确实拿不到可见内容），只是不计健康度。
 *
 * 必须同时满足 `terminalBeforeContent`：`empty_stream` 也覆盖「上游断流 / 空 body」的
 * EOF 分支，那是真实的供应商侧异常，必须继续计入熔断。
 *
 * 其余家族的 `empty_stream` 保持计入：anthropic / openai-chat / gemini 在正常空回复下
 * 仍会发出内容帧（如 `text_delta` 的空串所在的 content_block 系列；anthropic 请求级
 * 拒绝的 `message_delta.delta.stop_reason=refusal` 由分类器判为 content 直接提交），
 * 没有任何内容或明确拒绝就只吐终止帧属于畸形流，是真实的供应商侧异常。
 *
 * 其余 reason 一律计入：`gate_error` / `decode_error` 是真实上游错误帧或损坏载荷，
 * `idle_timeout` 是真实上游静默，`prebuffer_overflow` 是中性帧字节洪泛（超出内存上限）。
 * 中性帧数量超限不再产生失败（见 runStreamContentGate 的放行语义），因此不会计入熔断。
 */
export function isRequestScopedGateFailure(error: unknown): boolean {
  return (
    error instanceof StreamPrecommitError &&
    error.gateReason === "empty_stream" &&
    error.gateFamily === "openai-responses" &&
    error.terminalBeforeContent
  );
}

function buildGateErrorBody(
  reason: StreamGateFailureReason,
  detail: {
    family: ProtocolFamily;
    frameData?: string;
    framesSeen?: number;
    bufferedBytes?: number;
    echoExcludedBytes?: number;
    terminalBeforeContent?: boolean;
    upstreamStatusCode?: number;
  }
): string {
  if (reason === "gate_error" && detail.frameData) {
    // 上游错误帧原文（截断）：让错误规则/覆写与人工排查看到真实上游错误
    return detail.frameData.length > 2000 ? detail.frameData.slice(0, 2000) : detail.frameData;
  }
  return JSON.stringify({
    error: {
      type: "stream_gate_precommit",
      reason,
      family: detail.family,
      ...(detail.upstreamStatusCode !== undefined
        ? { upstream_status_code: detail.upstreamStatusCode }
        : {}),
      frames_seen: detail.framesSeen,
      buffered_bytes: detail.bufferedBytes,
      ...(detail.echoExcludedBytes ? { echo_excluded_bytes: detail.echoExcludedBytes } : {}),
      ...(reason === "empty_stream"
        ? { terminal_before_content: detail.terminalBeforeContent === true }
        : {}),
      ...(detail.frameData ? { frame_preview: detail.frameData.slice(0, 500) } : {}),
    },
  });
}

export type StreamGateMode = "off" | "shadow" | "enforce";

// Shadow 只做旁路诊断，不需要保留完整的大帧；超过该上限时让 parser
// 进入 observation-incomplete 语义，绝不能因为异常上游输入把 Node 堆撑大。
export const STREAM_SHADOW_OBSERVER_MAX_BUFFER_CHARACTERS = 1024 * 1024;

/**
 * 门控模式：系统设置快照优先（每请求的 provider-selector 读取与开机预热保鲜），
 * 无快照时回退 env STREAM_GATE_MODE。
 */
export function resolveStreamGateMode(): StreamGateMode {
  try {
    return getCachedProxyRuntimeSettings()?.streamGateMode ?? getEnvConfig().STREAM_GATE_MODE;
  } catch {
    return "off";
  }
}

/**
 * 是否允许在提交前扣留客户端字节。
 *
 * 只有 enforce 且未开启高并发模式时才扣留；off / shadow / 高并发一律 TTFB 优先，
 * 首个非空上游字节直达客户端。Replay owner 也不例外：坏流由 response-handler 的
 * StreamProtocolObserver 事后 abort（条目不发布），不再用「零字节 failover」换取
 * 首字节延迟——那会让关闭门控的部署仍然按首个内容帧交付。
 */
export function isStreamGatePrecommitActive(highConcurrencyMode: boolean): boolean {
  return resolveStreamGateMode() === "enforce" && !highConcurrencyMode;
}

export interface StreamGateCaps {
  prebufferEventCap: number;
  prebufferByteCap: number;
}

export function resolveStreamGateCaps(): StreamGateCaps {
  try {
    const env = getEnvConfig();
    return {
      prebufferEventCap: env.STREAM_GATE_PREBUFFER_EVENT_CAP,
      prebufferByteCap: env.STREAM_GATE_PREBUFFER_BYTE_CAP,
    };
  } catch {
    return { prebufferEventCap: 64, prebufferByteCap: 10 * 1024 * 1024 };
  }
}

export interface StreamGateOptions extends StreamGateCaps {
  family: ProtocolFamily;
  providerId: number;
  providerName: string;
  /** 上游响应真实 HTTP 状态，仅用于区分门控本地错误与上游错误的可观测性 */
  upstreamStatusCode?: number;
  /** 首个非空上游 chunk 到达时回调一次（调用方用于清除首字节计时器，恢复其原始语义） */
  onFirstByte?: () => void;
  /** 门控等待期的读间隔静默上限（毫秒；<=0 或未设不启用），对齐提交后 response-handler 的静默超时 */
  idleTimeoutMs?: number;
  /** 记录触发提交的帧信息（高并发模式下关闭以省开销） */
  captureCommitMarker?: boolean;
  /** 进程级共享前缀预算；生产路径必须传入，单元测试可省略。 */
  prebufferBudget?: StreamGatePrebufferBudget;
  /** Go owns the prefix and replays it after the gate commits. */
  externalPrefix?: boolean;
  prebufferLease?: StreamGatePrebufferLease;
  /** 等待共享预算时使用与上游请求相同的取消信号。 */
  abortSignal?: AbortSignal;
  /** 开始等待本地预算；竞速路径用它暂停本地 hedge 阈值。 */
  onBudgetWaitStart?: () => void;
  /** 本地预算获得或等待失败；恢复本地 hedge 阈值。 */
  onBudgetWaitEnd?: () => void;
}

/** 触发门控提交的帧/chunk 标记（用于 Message 详情可观测性）。 */
export interface StreamGateCommitMarker {
  /** 触发提交的帧序号（1-based，含中性前缀帧） */
  frameIndex: number;
  /** 触发提交的帧所在网络 chunk 序号（1-based） */
  chunkIndex: number;
  /** 触发提交的 SSE event 名（无事件行时为 null） */
  eventName: string | null;
  /** 提交时已缓冲的前缀字节数 */
  bufferedBytes: number;
  /** 被排除出字节计数的请求回显帧字节数 */
  echoExcludedBytes: number;
  /**
   * true = 中性帧数量达到 event 上限、尚未见到内容帧即放行；
   * false = 由内容帧（或 Responses 干净终态）触发的常规提交。
   */
  releasedBeforeContent: boolean;
}

export type StreamGateResult =
  | {
      committed: true;
      prefixChunks: Uint8Array[];
      framesSeen: number;
      readerDone: boolean;
      /** 与 commitMarker.releasedBeforeContent 同义；高并发模式不采集 marker 时仍可读取 */
      releasedBeforeContent: boolean;
      commitMarker: StreamGateCommitMarker | null;
      /** 前缀被下游消费或放弃后释放；所有权随 committed 结果转移。 */
      prebufferLease: StreamGatePrebufferLease | null;
    }
  | { committed: false; error: Error };

/**
 * 对上游 SSE body reader 执行首个有效内容门控。
 *
 * 提交时返回缓冲前缀（含触发提交的 content 帧所在 chunk）与 framesSeen；
 * reader 所有权归还调用方（committed 且 readerDone=false 时后续字节仍在 reader 上）。
 * 失败时错误对象已按语义构造，reader 由调用方负责 cancel。
 */
export async function runStreamContentGate(
  reader: ReadableStreamDefaultReader<Uint8Array>,
  options: StreamGateOptions
): Promise<StreamGateResult> {
  const gateStarted = performance.now();
  let prebufferLease: StreamGatePrebufferLease | null = null;
  let leaseTransferred = false;
  let parserDepthBytes = 16 * 1024;
  let parserLease: StreamGatePrebufferLease | null = null;
  const parser = new ProbedSseFrames(options.family, options.prebufferByteCap, (bytes) => {
    if (bytes <= parserDepthBytes) return;
    if (store && !store.growScratchBy(bytes - parserDepthBytes)) throw new LocalCapacityError();
    if (parserLease && !parserLease.tryGrow(parserLease.reservedBytes + bytes - parserDepthBytes)) {
      throw new LocalCapacityError();
    }
    parserDepthBytes = bytes;
  });
  let store: ByteStore | null = null;
  const buffered = new BufferedByteChunks();
  let bufferedBytes = 0;
  let echoExcludedBytes = 0;
  let framesSeen = 0;
  let chunkIndex = 0;
  let firstByteSeen = false;

  const failure = (
    reason: StreamGateFailureReason,
    frameData?: string,
    terminalBeforeContent = false
  ): StreamGateResult => {
    const workingLease = parserLease ?? prebufferLease;
    const inferenceText = reason === "gate_error" ? parser.lastFrame?.inferenceText : undefined;
    if (
      inferenceText &&
      inferenceText.length > 2000 &&
      workingLease &&
      !workingLease.tryGrow(workingLease.reservedBytes + inferenceText.length * 16)
    ) {
      return { committed: false, error: new LocalCapacityError() };
    }
    return {
      committed: false,
      error: new StreamPrecommitError(reason, {
        family: options.family,
        providerId: options.providerId,
        providerName: options.providerName,
        frameData,
        inferenceText,
        framesSeen,
        bufferedBytes,
        echoExcludedBytes,
        terminalBeforeContent,
        upstreamStatusCode: options.upstreamStatusCode,
      }),
    };
  };
  const exceedsByteCap = () =>
    bufferedBytes - Math.min(echoExcludedBytes, options.prebufferByteCap) >
    options.prebufferByteCap;

  const commit = (
    eventName: string | null,
    readerDone: boolean,
    releasedBeforeContent = false
  ): StreamGateResult => {
    const retainedPrefixBytes = store?.retainedByteLength ?? buffered.retainedByteLength;
    const prefixChunks = store ? store.takeChunks() : buffered.take();
    // 读取期间需要覆盖 parser、输入副本和前缀的最坏峰值；提交后 parser
    // 已停止，租约只需覆盖仍挂在下游 pending slot 中的实际 backing bytes。
    prebufferLease?.shrinkTo(store?.spilled ? STORE_SCRATCH_BYTES : retainedPrefixBytes);
    if (store && prebufferLease) {
      const ownedStore = store;
      const ownedLease = prebufferLease;
      prebufferLease = {
        get reservedBytes() {
          return ownedLease.reservedBytes;
        },
        tryGrow: (bytes) => ownedLease.tryGrow(bytes),
        shrinkTo: (bytes) => ownedLease.shrinkTo(bytes),
        ...(ownedStore.spilled ? { readPrefix: () => ownedStore.readPrefix() } : {}),
        release: () => {
          if (!ownedStore.spilled) ownedLease.release();
          void ownedStore
            .dispose(() => ownedLease.release())
            .catch((error) =>
              logger.warn("[StreamGate] Prefix cleanup failed", { error: String(error) })
            );
        },
      };
      // 提交后 finally 不再兜底；落盘前缀的文件清理同样交给请求作用域兜底。
      attachRequestMemory(prebufferLease);
    }
    leaseTransferred = true;
    return {
      committed: true,
      prefixChunks,
      framesSeen,
      readerDone,
      releasedBeforeContent,
      commitMarker: options.captureCommitMarker
        ? {
            frameIndex: framesSeen,
            chunkIndex,
            eventName,
            bufferedBytes,
            echoExcludedBytes,
            releasedBeforeContent,
          }
        : null,
      prebufferLease,
    };
  };

  /**
   * 中性帧数量达到 event 上限：放行而非失败。
   *
   * 此时所有已见帧都是中性帧（error/malformed/空流在更早的分支已返回失败），
   * 字节量也在 byte 上限以内，说明上游仍在正常地产出协议帧，只是首个内容帧来得晚
   * （例如长思考期间的空 thinking_delta、ping、tool_use 的 content_block_start）。
   * 继续扣住只会让客户端长时间收不到任何字节；判成失败则会杀掉正常响应、计入熔断，
   * 并在共用上游的供应商之间重复同样的结果。放行后流按门控关闭时的语义透传，
   * 之后出现的协议错误由 response-handler 与 replay 终态屏障处理。
   */
  const release = (eventName: string | null): StreamGateResult => {
    logger.info("StreamGate: neutral frame budget exhausted before first content, releasing", {
      providerId: options.providerId,
      providerName: options.providerName,
      family: options.family,
      framesSeen,
      bufferedBytes,
      prebufferEventCap: options.prebufferEventCap,
    });
    return commit(eventName, false, true);
  };

  try {
    if (options.externalPrefix) {
      // Go owns the bytes, but Node still owns the JSON probe and error preview.
      const governor = getMemoryGovernor();
      parserLease = options.prebufferLease ?? governor.tryLease(STORE_SCRATCH_BYTES, "gate");
      if (!parserLease) {
        options.onBudgetWaitStart?.();
        try {
          parserLease = await governor.acquire(
            STORE_SCRATCH_BYTES,
            options.abortSignal,
            20_000,
            "gate"
          );
        } finally {
          options.onBudgetWaitEnd?.();
        }
      }
    } else if (options.prebufferLease) {
      prebufferLease = options.prebufferLease;
      store = new ByteStore(prebufferLease, { signal: options.abortSignal });
    } else if (options.prebufferBudget) {
      if (options.abortSignal?.aborted) {
        return { committed: false, error: abortSignalError(options.abortSignal) };
      }
      const reservationBytes = STORE_SCRATCH_BYTES;
      const budgetSnapshot = options.prebufferBudget.snapshot();
      // snapshot 与 acquire 之间没有异步边界；只在本次调用确实会进入 FIFO
      // 队列时暂停供应商计时，避免正常热路径反复清除并重建 timer。
      const waitsForBudget =
        reservationBytes <= budgetSnapshot.limit &&
        (budgetSnapshot.waiting > 0 ||
          budgetSnapshot.reservedBytes + reservationBytes > budgetSnapshot.limit);
      if (waitsForBudget) options.onBudgetWaitStart?.();
      try {
        prebufferLease = await options.prebufferBudget.acquire(
          reservationBytes,
          options.abortSignal
        );
        store = new ByteStore(prebufferLease, { signal: options.abortSignal });
      } catch (error) {
        return {
          committed: false,
          error: error instanceof Error ? error : new Error(String(error)),
        };
      } finally {
        if (waitsForBudget) options.onBudgetWaitEnd?.();
      }
    }

    while (true) {
      let readResult: ReadableStreamReadResult<Uint8Array>;
      try {
        const raced = await readWithIdleTimeout(reader, options.idleTimeoutMs);
        if (raced === IDLE_TIMEOUT) {
          return failure("idle_timeout");
        }
        readResult = raced;
      } catch (readError) {
        // 首字节超时 abort / 客户端断开 / 传输错误：原样上抛，调用方按来源归类
        return {
          committed: false,
          error: readError instanceof Error ? readError : new Error(String(readError)),
        };
      }

      if (readResult.done) {
        // 冲刷尾部未终止帧（无结尾空行的流）
        let sawTerminal = false;
        let trailingResult: StreamGateResult | null = null;
        try {
          parser.finishVisit((eventName, data) => {
            framesSeen++;
            const verdict = parser.lastFrame!.verdict;
            if (verdict === "content") {
              trailingResult = commit(eventName, true);
              return false;
            }
            if (verdict === "error") {
              trailingResult = failure("gate_error", data);
              return false;
            }
            if (verdict === "malformed") {
              trailingResult = failure("decode_error", data);
              return false;
            }
            if (
              verdict === "terminal" &&
              options.family === "openai-responses" &&
              parser.lastFrame!.acceptTerminal
            ) {
              trailingResult = commit(eventName, true);
              return false;
            }
            if (verdict === "terminal") sawTerminal = true;
            // EOF 冲刷不按帧数判失败：流已结束，放行没有意义；尾部帧数受 parser 字节上限
            // 约束，最终按内容 / 终止帧 / 空流正常归类。
            return true;
          });
        } catch (error) {
          if (error instanceof SseFrameBufferLimitError) {
            return failure("prebuffer_overflow");
          }
          throw error;
        }
        if (trailingResult) return trailingResult;
        // 无终止帧的 EOF 是供应商断流；终止帧先于内容则是请求作用域空结果。
        return failure("empty_stream", undefined, sawTerminal);
      }

      const chunk = readResult.value;
      if (!chunk || chunk.byteLength === 0) {
        continue;
      }
      if (!firstByteSeen) {
        firstByteSeen = true;
        // 上游已开始响应：调用方在此清除首字节计时器（保持「首字节」而非「首内容」语义）
        options.onFirstByte?.();
      }
      chunkIndex++;
      // 回显豁免最多把门禁前缀抬到 2×cap。先检查再持有引用，避免一个
      // 超大网络 chunk 在帧分类和事后检查之前直接越过宣称的内存边界。
      if (chunk.byteLength > options.prebufferByteCap * 2 - bufferedBytes) {
        return failure("prebuffer_overflow");
      }
      if (store) await store.append(chunk);
      else if (!options.externalPrefix) buffered.append(chunk);
      bufferedBytes += chunk.byteLength;
      const scratchBytes =
        STORE_SCRATCH_BYTES +
        Math.max(0, Math.min(bufferedBytes, 64 * 1024) - 8192) * 2 +
        parserDepthBytes -
        16 * 1024;
      if (store) await store.reserveScratch(scratchBytes);
      if (parserLease && scratchBytes > parserLease.reservedBytes) {
        const grown = parserLease.tryGrowAsync
          ? await parserLease.tryGrowAsync(scratchBytes, options.abortSignal)
          : parserLease.tryGrow(scratchBytes);
        if (!grown) throw new LocalCapacityError();
      }

      let frameResult: StreamGateResult | null = null;
      try {
        parser.visit(chunk, (eventName, data) => {
          framesSeen++;
          const verdict: FrameVerdict = parser.lastFrame!.verdict;
          if (verdict === "content") {
            frameResult = exceedsByteCap()
              ? failure("prebuffer_overflow")
              : commit(eventName, false);
            return false;
          }
          if (verdict === "error") {
            frameResult = failure("gate_error", data);
            return false;
          }
          if (verdict === "malformed") {
            frameResult = failure("decode_error", data);
            return false;
          }
          if (verdict === "terminal") {
            if (options.family === "openai-responses" && parser.lastFrame!.acceptTerminal) {
              frameResult = exceedsByteCap()
                ? failure("prebuffer_overflow")
                : commit(eventName, false);
            } else {
              frameResult = failure("empty_stream", data, true);
            }
            return false;
          }
          // neutral: 继续缓冲；请求回显帧的载荷不计入字节上限。
          if (parser.lastFrame!.echo) {
            echoExcludedBytes += parser.lastFrame!.dataBytes;
          }
          if (framesSeen > options.prebufferEventCap) {
            // 帧数上限只决定何时放行；字节超限仍是内存保护意义上的失败
            frameResult = exceedsByteCap() ? failure("prebuffer_overflow") : release(eventName);
            return false;
          }
          return true;
        });
      } catch (error) {
        if (error instanceof SseFrameBufferLimitError) {
          return failure("prebuffer_overflow");
        }
        throw error;
      }
      if (frameResult) return frameResult;

      // 豁免额度以 cap 为自身上限：伪装成回显的中性帧最多把缓冲总量抬到 2×cap，不会无界占用内存
      if (exceedsByteCap()) {
        return failure("prebuffer_overflow");
      }
    }
  } catch (error) {
    return { committed: false, error: error instanceof Error ? error : new Error(String(error)) };
  } finally {
    parserLease?.release();
    if (parserLease || options.prebufferBudget || options.prebufferLease)
      getMemoryGovernor().observe("gate", performance.now() - gateStarted, bufferedBytes);
    if (!leaseTransferred) {
      buffered.clear();
      const spilled = store?.spilled;
      const cleanup = store
        ?.dispose(() => prebufferLease?.release())
        .catch((error) =>
          logger.warn("[StreamGate] Prefix cleanup failed", { error: String(error) })
        );
      // 失败结果不等待磁盘关闭/删除；清理回调在 I/O 实际结束后归还额度。
      if (!spilled) await cleanup;
      if (!store) prebufferLease?.release();
    }
  }
}

const IDLE_TIMEOUT = Symbol("stream_gate_idle_timeout");

/**
 * 单次 read 与静默计时器竞速。计时器胜出时挂起的 read 由调用方随后的
 * reader.cancel 收尾；对其附加空 catch 防止孤儿 rejection。
 */
async function readWithIdleTimeout(
  reader: ReadableStreamDefaultReader<Uint8Array>,
  idleTimeoutMs: number | undefined
): Promise<ReadableStreamReadResult<Uint8Array> | typeof IDLE_TIMEOUT> {
  if (!idleTimeoutMs || idleTimeoutMs <= 0) {
    return reader.read();
  }
  const readPromise = reader.read();
  let timer: NodeJS.Timeout | undefined;
  try {
    return await Promise.race([
      readPromise,
      new Promise<typeof IDLE_TIMEOUT>((resolve) => {
        timer = setTimeout(() => resolve(IDLE_TIMEOUT), idleTimeoutMs);
      }),
    ]);
  } finally {
    clearTimeout(timer);
    readPromise.catch(() => undefined);
  }
}

/** 拼接门控前缀字节（供竞速败者计费 drain 恢复 usage 时复用现有单块逻辑）。 */
export function concatChunks(chunks: Uint8Array[]): Uint8Array<ArrayBuffer> | null {
  if (chunks.length === 0) return null;
  if (chunks.length === 1) {
    const only = chunks[0];
    // Web Streams 允许 SharedArrayBuffer-backed view；Response BodyInit 的
    // DOM 类型则要求 ArrayBuffer-backed view。正常路径零拷贝，只有确实
    // 不是 ArrayBuffer 时才复制一次，避免把类型问题扩散到调用方。
    return only.buffer instanceof ArrayBuffer
      ? (only as Uint8Array<ArrayBuffer>)
      : new Uint8Array(only);
  }
  let total = 0;
  for (const chunk of chunks) total += chunk.byteLength;
  const out = new Uint8Array(total);
  let offset = 0;
  for (const chunk of chunks) {
    out.set(chunk, offset);
    offset += chunk.byteLength;
  }
  return out;
}

function abortSignalError(signal: AbortSignal): Error {
  return signal.reason instanceof Error ? signal.reason : new DOMException("Aborted", "AbortError");
}

/**
 * shadow 模式旁路观察者：不缓冲不 failover，只统计
 * 「首非空字节 vs 首有效内容帧」的延迟差与提交前的判定分布，
 * 在首个 content 帧出现时打一条低敏日志（无 body 原文），用于灰度前评估。
 */
export interface ShadowGateObserver {
  observe(chunk: Uint8Array): void;
}

export function createShadowGateObserver(context: {
  family: ProtocolFamily;
  providerId: number;
  providerName: string;
}): ShadowGateObserver {
  const parser = new SseFrameParser({
    maxBufferedCharacters: STREAM_SHADOW_OBSERVER_MAX_BUFFER_CHARACTERS,
  });
  const verdictCounts: Record<FrameVerdict, number> = {
    content: 0,
    error: 0,
    malformed: 0,
    terminal: 0,
    neutral: 0,
  };
  let firstByteAt: number | null = null;
  let reported = false;

  return {
    observe(chunk: Uint8Array): void {
      if (reported) return;
      try {
        if (firstByteAt === null && chunk.byteLength > 0) {
          firstByteAt = Date.now();
        }
        parser.visit(chunk, (eventName, data) => {
          const verdict = classifyFrame(context.family, eventName, data);
          verdictCounts[verdict]++;
          if (verdict === "content" || verdict === "error" || verdict === "malformed") {
            reported = true;
            logger.info("StreamGate[shadow]: first decisive frame observed", {
              providerId: context.providerId,
              providerName: context.providerName,
              family: context.family,
              decisiveVerdict: verdict,
              // 现状「首非空字节即提交」与门控「首有效内容才提交」的判定分歧：
              // divergent=true 表示门控会推迟提交（中性前缀）或触发 failover（error/malformed）
              divergent:
                verdict !== "content" || verdictCounts.neutral + verdictCounts.terminal > 0,
              firstContentLagMs: firstByteAt === null ? null : Date.now() - firstByteAt,
              verdictCounts: { ...verdictCounts },
            });
            return false;
          }
          return true;
        });
      } catch {
        // shadow 观察绝不影响热路径
        reported = true;
      }
    },
  };
}
