# HTTP 压缩

CCH 分别与客户端和供应商协商压缩。请求中的 `Accept-Encoding` 表示客户端能解压哪些响应。响应中的同名字段表示服务器能解压哪些后续请求体。实际压缩过的正文用 `Content-Encoding` 标识。

## Codex 接入

官方 Codex CLI 0.180.0 通过 HTTP 连接 CCH 时会自动声明支持 zstd 和 gzip。CCH 默认优先协商 zstd，无需在 `config.toml` 添加 `Accept-Encoding`。该版本未启用 Brotli 解码，请勿手动声明 `br`。旧版客户端如果缺少解码器，请先升级，手写请求头无法补上解码能力。

官方 Codex 仅在符合其后端认证和供应商条件时自动压缩上传的请求体，使用自定义 CCH 地址时通常发送未压缩的 JSON。

参见 Codex 的 [HTTP 解码支持](https://github.com/openai/codex/blob/rust-v0.180.0/codex-rs/http-client/Cargo.toml#L17) 和 [请求压缩条件](https://github.com/openai/codex/blob/rust-v0.180.0/codex-rs/core/src/client.rs#L2270-L2279)。

## 转发行为

Docker、`bun run start` 和 `bun run start:node` 均通过 CCH 自定义 HTTP 服务器发送压缩响应。开发时可用 `bun run dev:server` 验证。直接运行 `next dev` 时，响应压缩由 Next.js 处理。

- **客户端与 CCH**　CCH 能接收 zstd、Brotli（`br`）和 gzip 压缩的 JSON。对于 JSON 和 SSE 响应，按客户端声明的权重选择编码，等权时依次优先 zstd、br、gzip。未声明时 CCH 不主动压缩。范围请求、已有编码的响应和禁止转换的响应不再压缩。
- **CCH 与供应商**　为兼容禁止转码的 SSE，CCH 根据客户端接受的编码向上游协商。三种编码等权时发送 `Accept-Encoding: zstd, br;q=0.9, gzip;q=0.8`。Codex 默认的 `zstd,gzip` 会转成 `Accept-Encoding: zstd, gzip;q=0.8`。客户端拒绝明文且 CCH 能压缩响应时，CCH 仅向上游保留最低优先级的明文回退（`identity;q=0.001`）。如果上游仍返回明文 JSON 或 SSE，CCH 会按客户端要求压缩，禁止转换时返回 HTTP 406。
- **禁止转换的响应**　如果供应商在已压缩的 JSON 或 SSE 上标明 `Cache-Control: no-transform`，同协议串行转发会保留发给客户端的原始压缩字节，只解压内部检查和计费的副本。此时省略 `Accept-Encoding` 不限制已有编码，显式拒绝该编码或发送空值则返回 HTTP 406。CCH 从压缩帧解码出的文本生成回放响应时，会按本次请求重新协商编码。上游直接返回的明文 JSON 在回放时仍遵守 `no-transform`。重试时如果客户端禁止明文，CCH 返回 HTTP 406，不会自动重发 POST。
- **压缩上传**　仅适用于完成改写的普通 JSON POST。可在供应商自定义请求头里设置 `{"Content-Encoding":"zstd"}`、`gzip` 或 `br` 指定首选编码，设置 `{"Content-Encoding":"identity"}` 始终禁用上传压缩。原始字节透传、multipart、WebSocket 消息、带正文摘要或 `no-transform` 的请求不参与。

Brotli 使用质量等级 2 和 128 KiB 窗口。流式响应每次写入后立即刷新。

## 上游压缩探测

在「系统设置」中切换「上游压缩探测」（`enableCompressionProbe`）。它只影响 CCH 与供应商之间的 HTTP 请求，不改变客户端的压缩协商。

**默认关闭**。未指定上传编码时，首次发送未压缩的 JSON。如果供应商在成功响应中用 `Accept-Encoding` 声明了支持的请求体编码，CCH 在响应完成后记住该声明。后续对同一资源的上传优先用供应商仍接受的静态首选编码。仅当 HTTP 415 的 `Accept-Encoding` 明确排除当前编码且给出可用替代项时，换编码重试一次。流式响应始终按常规权重协商。

**开启后**，即使供应商未声明支持，也会主动尝试以下两种方式。

- **上传 JSON**　未配置时先用 zstd。收到 HTTP 415 或明确表示无法解压或解析请求体的 400、422 时，按上游声明换用可接受的编码。未声明时依次尝试 gzip、br、明文，每种最多一次。HTTP 411 要求固定长度时直接回退到明文。超时、断流、限流和普通参数错误不触发压缩重试。
- **接收流式响应**　如果优先请求 zstd 却收到禁止转码的 br 或 gzip 流，CCH 先原样交付。客户端允许明文时，下一次同一资源的流式请求只协商 zstd 和明文。只有选中的 zstd 流正常结束并通过校验后才沿用该偏好。探测期间的并发请求或探测失败后的请求仍按常规方式协商，不会为更换响应编码重发请求。

每个工作进程按供应商和 URL 缓存协商结果，上传还区分开关状态和首选编码。记录约 12 小时后在下次访问时失效，命中不续期。缓存容量有限，进程重启或记录被淘汰后重新协商。供应商连接测试按相同策略上传，不读写转发缓存。

## zstd 等级

默认使用 2 级。每个工作进程在有压缩需求时每秒采样一次 CPU 使用率，有 CPU 配额的 Linux 容器优先使用 cgroup 统计。新请求和响应读取缓存的等级，传输过程中保持不变。空闲后停止采样，恢复时从 2 级开始。

| CPU 使用率 | zstd 等级 |
| --- | --- |
| 低于 45% | 3 |
| 45% 至 85%（含两端） | 2 |
| 超过 85% 至 95% | 1 |
| 超过 95% | -1 |

Docker 镜像包含 `libzstd1`。自行部署 Go 网关时，建议安装系统的 `libzstd`。缺少该库时网关使用纯 Go 编码器，其 -1、1、2 级会映射到同一快速档。
