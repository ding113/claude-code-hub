# HTTP 压缩

CCH 分别与客户端和供应商协商压缩。请求中的 `Accept-Encoding` 表示客户端能解压哪些响应。响应中的同名字段表示服务器能解压哪些后续请求体。实际压缩过的正文用 `Content-Encoding` 标识。

## Codex 接入

官方 Codex CLI 0.180.0 通过 HTTP 连接 CCH 时会自动声明支持 zstd 和 gzip。CCH 默认优先协商 zstd，无需在 `config.toml` 添加 `Accept-Encoding`。旧版客户端如果缺少解码器，请先升级，手写请求头无法补上解码能力。

官方 Codex 仅在符合其后端认证和供应商条件时自动压缩上传的请求体，使用自定义 CCH 地址时通常发送未压缩的 JSON。

参见 Codex 的 [HTTP 解码支持](https://github.com/openai/codex/blob/rust-v0.180.0/codex-rs/http-client/Cargo.toml#L17) 和 [请求压缩条件](https://github.com/openai/codex/blob/rust-v0.180.0/codex-rs/core/src/client.rs#L2270-L2279)。

## 转发行为

Docker、`bun run start` 和 `bun run start:node` 均通过 CCH 自定义 HTTP 服务器发送压缩响应。开发时可用 `bun run dev:server` 验证。直接运行 `next dev` 时，响应压缩由 Next.js 处理。

- **客户端与 CCH**　CCH 能接收 zstd、gzip 压缩的 JSON。对于 JSON 和 SSE 响应，按客户端声明的权重选择编码，等权时优先 zstd。未声明时保持明文。范围请求、已有编码的响应和禁止转换的响应不再压缩。
- **CCH 与供应商**　CCH 只向上游声明客户端接受的编码。两种编码等权时，CCH 优先请求 zstd，保留 gzip 和客户端允许的明文回退。例如 Codex 默认的 `zstd,gzip` 会转成 `Accept-Encoding: zstd, gzip;q=0.8`。上游决定实际返回的编码，CCH 使用解压后的内容检查、计费和回放。
- **忽略权重的供应商**　如果优先请求 zstd 却收到禁止转码的 gzip 流，CCH 先原样交付。客户端允许明文时，下一次同一供应商、同一 URL 的流式请求会单独协商 zstd。成功则沿用，否则恢复双编码协商。每个工作进程记忆 5 分钟，不为换响应编码重发请求。
- **直发 SSE**　如果供应商在已压缩的 SSE 上标明 `Cache-Control: no-transform`，Go 网关和 Node 的同协议串行转发会保留发给客户端的原始压缩字节，只解压内部检查和计费的副本。此时省略 `Accept-Encoding` 不限制已有编码，显式拒绝该编码或发送空值则返回 HTTP 406。
- **压缩上传**　普通 JSON POST 默认首次发送明文。供应商在成功响应中通过 `Accept-Encoding` 声明支持后，CCH 会压缩发往该供应商同一 URL 的后续请求。每个工作进程缓存协商结果 5 分钟。只收到压缩响应时不会据此推断上传能力。带正文摘要或 `no-transform` 的请求不再压缩。
- **已知支持上传压缩的供应商**　可以在供应商的自定义请求头中设置 `{"Content-Encoding":"zstd"}` 或 `{"Content-Encoding":"gzip"}`，让首次请求和连接测试就使用该编码。CCH 在完成请求改写后压缩。只有 HTTP 415 响应的 `Accept-Encoding` 明确排除当前编码且存在可用替代项时，才会换用该编码重试一次。原始字节透传、multipart 和 WebSocket 消息不参与该协商。

## zstd 等级

默认使用 2 级。每个工作进程在有压缩需求时每秒采样一次 CPU 使用率，有 CPU 配额的 Linux 容器优先使用 cgroup 统计。新请求和响应读取缓存的等级，传输过程中保持不变。空闲后停止采样，恢复时从 2 级开始。

| CPU 使用率 | zstd 等级 |
| --- | --- |
| 低于 45% | 3 |
| 45% 至 85%（含两端） | 2 |
| 超过 85% 至 95% | 1 |
| 超过 95% | -1 |

Docker 镜像包含 `libzstd1`。自行部署 Go 网关时，建议安装系统的 `libzstd`。缺少该库时网关使用纯 Go 编码器，其 -1、1、2 级会映射到同一快速档。
