<p align="right">
  <a href="./README.en.md" aria-label="Switch to English version of this README">English</a> | <strong>中文</strong>
</p>

<div align="center">

# CC Hub

**🚀 智能 AI API 代理中转服务平台｜面向团队的多供应商统一接入、弹性调度与精细化运营中心**

[![Container Image](https://img.shields.io/badge/ghcr.io-ding113%2Fclaude--code--hub-181717?logo=github)](https://github.com/ding113/claude-code-hub/pkgs/container/claude-code-hub)
[![License](https://img.shields.io/github/license/ding113/claude-code-hub)](LICENSE)
[![GitHub Stars](https://img.shields.io/github/stars/ding113/claude-code-hub)](https://github.com/ding113/claude-code-hub/stargazers)
[![Telegram Group](https://img.shields.io/badge/Telegram-交流群-blue?logo=telegram)](https://t.me/ygxz_group)
[![Ask DeepWiki](https://deepwiki.com/badge.svg)](https://deepwiki.com/ding113/claude-code-hub)

CC Hub 通过 Next.js 16 + Hono + PostgreSQL + Redis 组合，实现 Claude/OpenAI 兼容 API 代理、智能负载均衡、实时监控、价格管理与自动化文档，帮助团队安全、可观测地管理多家 AI 服务商。

💬 **加入讨论**：有部署、功能或技术问题？欢迎加入 [Telegram 交流群](https://t.me/ygxz_group) 与社区一起讨论！

</div>

---

> [!IMPORTANT]
> **当前项目正处于积极重构阶段**
>
> CC Hub 的重构版本 CC Hub Plus 预计将于第三季度以 AGPL 形式开源。CC Hub Plus 致力于打造高性能、稳定的商用级 LLM 网关，提供格式转换、隐私过滤、模型广场、充值计费等完善的商用功能，并显著提升转发核心的理论性能。重构版本开发期间，Node.js 版本的开发进度和社区支持可能延误，敬请理解。

<table>
<tr>
<td width="200">
<a href="https://cubence.com/signup?code=SCE7Y3QR&source=cch">
<img src="public/readme/cubence.jpg" alt="Cubence Logo" width="180"/>
</a>
</td>
<td>
<b>💎 特别优惠</b>：<a href="https://cubence.com/signup?code=SCE7Y3QR&source=cch">Cubence</a> 一家稳定高效的AI服务中转平台，为 Claude Code、Codex、Gemini 等AI工具提供中转服务，有着不错的稳定性和性价比。<br/>
Cubence 为 CCH 的使用用户提供了特别的优惠折扣：在购买时使用优惠券 <code>DING113CCH</code>，可享受 <b>10% 优惠折扣</b> → <a href="https://cubence.com/signup?code=SCE7Y3QR&source=cch">立即访问</a>
</td>
</tr>
</table>

<table>
<tr>
<td width="200">
<a href="https://www.packyapi.com/register?aff=withcch">
<img src="public/readme/packycode.png" alt="PackyCode Logo" width="180"/>
</a>
</td>
<td>
<b>💎 特别优惠</b>：感谢 <a href="https://www.packyapi.com/register?aff=withcch">PackyCode</a> 赞助本项目！PackyCode 是一家稳定、高效的 API 中转服务商，提供 Claude Code、Codex、Gemini 等多种中转服务。<br/>
PackyCode 为本软件的用户提供了特别优惠，使用此链接注册并在充值时填写优惠码 <code>WITHCCH</code>，可享受 <b>9 折优惠</b> → <a href="https://www.packyapi.com/register?aff=withcch">立即访问</a>
</td>
</tr>
</table>

<table>
<tr>
<td width="200">
<a href="https://co.yes.vg/register?ref=ygxz">
<img src="public/readme/yescode.png" alt="YesCode Logo" width="180"/>
</a>
</td>
<td>
<b>💎 特别优惠</b>：<a href="https://co.yes.vg/register?ref=ygxz">YesCode</a> 是一家低调务实的 AI API 中转服务商，专注于为开发者提供稳定可靠的 Claude、Codex、Gemini 等模型接入服务，以扎实的技术底蕴和持续稳定的服务质量赢得用户信赖。<br/>
通过此链接注册即可体验 → <a href="https://co.yes.vg/register?ref=ygxz">立即访问</a>
</td>
</tr>
</table>

<table>
<tr>
<td width="200">
<a href="https://aigocode.com/invite/QDNEJJAH">
<img src="public/readme/aigocode.jpg" alt="AIGoCode Logo" width="180"/>
</a>
</td>
<td>
<b>💎 特别优惠</b>：<a href="https://aigocode.com/invite/QDNEJJAH">AIGoCode</a> 是一个集成了 Claude Code、Codex 以及 Gemini 最新模型的一站式平台，为你提供稳定、高效且高性价比的 AI 编程服务。提供灵活的订阅计划，可包月可套餐，零封号风险，国内直连，无需魔法，超大积分池，极速响应。<br/>
AIGoCode 为 CCH 的用户提供了特别福利，通过此链接注册的用户首次充值可以获得额外 <b>10% 奖励额度</b> → <a href="https://aigocode.com/invite/QDNEJJAH">立即访问</a>
</td>
</tr>
</table>

<table>
<tr>
<td width="200">
<a href="https://pateway.ai/?ch=1ycdoum&aff=T8FV5H42">
<img src="public/readme/pateway.png" alt="PatewayAI Logo" width="180"/>
</a>
</td>
<td>
<b>💎 特别优惠</b>：<a href="https://pateway.ai/?ch=1ycdoum&aff=T8FV5H42">PatewayAI</a> 是一家面向重度 AI 开发者、专注官方直连的高品质模型 API 中转服务商。提供 Claude 全系列与 Codex 系列模型，100% 官方源直供，不掺假不注水，欢迎检验。计费透明，Token 级账单可逐笔核验。<br/>
同时支持企业级高并发，并为企业客户提供了专业的管理平台，企业客户可签订正式合同并开具发票，更多详情进入官网获取联系方式。<br/>
现在通过 <a href="https://pateway.ai/?ch=1ycdoum&aff=T8FV5H42">此链接注册</a> 即送 <b>$3 试用额度</b>，用户充值低至 <b>6 折</b>，邀请好友双向赠送，邀请奖励可达 <b>$150</b>。
</td>
</tr>
</table>

## ✨ 核心功能 Highlights

- 🤖 **智能负载均衡**：权重 + 优先级 + 分组调度，内置熔断保护与最多 3 次故障转移，保障请求稳定。
- **Go 路由网关**：镜像内置基于 [llm-routing-core](https://github.com/CCH-HQ/llm-routing-core) 的 `cch-gateway`，由它处理请求体、按优先级与权重选择供应商、维护上游连接并转发流式响应；认证、限流、过滤与计费仍由 Node 负责。高并发下吞吐明显更高，大请求体时峰值内存更低；仍是单镜像，部署方式不变。
- 🧩 **多供应商管理**：同时接入 Claude、Codex、Gemini CLI、OpenAI Compatible，自定义模型重定向与 HTTP/HTTPS/SOCKS 代理。
- 🛡️ **限流与并发控制**：RPM、金额（5 小时/周/月）、并发 Session 多维限制，Redis Lua 脚本确保原子性与 Fail-Open 降级。
- 📘 **自动化 OpenAPI 文档**：39 个 REST 端点由 Server Actions 自动生成 OpenAPI 3.1.0，Swagger + Scalar UI 双界面即刻试用。
- 📊 **实时监控与统计**：仪表盘、活跃 Session、消耗排行榜、决策链记录、代理状态追踪，秒级掌控运行态势。
- 💰 **价格表管理**：分页查询 + SQL 优化，支持搜索防抖、LiteLLM 同步，千级模型也能快速检索。
- 🔁 **Session 管理**：5 分钟上下文缓存，记录决策链，避免频繁切换供应商并保留全链路审计。
- 🔄 **OpenAI 兼容端点**：支持 `/v1/chat/completions`（OpenAI 兼容格式），工具调用与 reasoning 字段透传，严格同格式路由，无跨格式转换。

## ⚡️ 快速开始 Quick Start

### 环境要求

- Docker 与 Docker Compose（推荐使用最新版本）
- 可选（本地开发）：Node.js 22.23.4+ / 24.22.1+ / 26.15.1+（入站请求体解压依赖原生 `node:zlib`，这些版本包含 Brotli 解码越界写入漏洞 CVE-2026-111497 的修复；26.x 线还需包含 JSON 解析器内存破坏漏洞 CVE-2026-143945 的修复），Bun ≥ 1.4.3
- 可选（手动部署 `bun run start`）：Go ≥ 1.27.5，用于构建 `cch-gateway`；没有 Go 或在原生 Windows 上可改用 `bun run start:node`

### 🚀 一键部署脚本（✨ 推荐方式，全自动安装）

一键部署脚本会**自动完成**以下所有步骤：

- 检查并安装 Docker 和 Docker Compose（Linux/macOS 支持自动安装）
- 创建部署目录并配置文件
- 生成安全的管理员令牌和数据库密码
- 启动所有服务并等待健康检查
- 显示访问地址和管理员令牌

**Linux / macOS:**

```bash
# 下载并运行部署脚本
curl -fsSL https://raw.githubusercontent.com/ding113/claude-code-hub/main/scripts/deploy.sh -o deploy.sh
chmod +x deploy.sh
./deploy.sh
```

或者使用 wget：

```bash
wget https://raw.githubusercontent.com/ding113/claude-code-hub/main/scripts/deploy.sh
chmod +x deploy.sh
./deploy.sh
```

**Windows (PowerShell 管理员模式):**

```powershell
# 下载并运行部署脚本
Invoke-WebRequest -Uri "https://raw.githubusercontent.com/ding113/claude-code-hub/main/scripts/deploy.ps1" -OutFile "deploy.ps1"
Set-ExecutionPolicy -ExecutionPolicy Bypass -Scope Process -Force
.\deploy.ps1
```

**部署目录：**

- Linux: `/www/compose/claude-code-hub`
- macOS: `~/Applications/claude-code-hub`
- Windows: `C:\ProgramData\claude-code-hub`

**分支选择：**

脚本会提示选择部署分支：

- `main`（默认）：稳定版本，推荐生产环境使用
- `dev`：开发版本，包含最新功能，用于测试

**重要提示：**

- ⚠️ 请妥善保存脚本输出的**管理员令牌**（Admin Token），这是登录后台的唯一凭证！
- ⚠️ Windows 用户：如果未安装 Docker Desktop，脚本会自动打开下载页面

### 三步启动（Docker Compose）

1. **克隆项目并配置环境**

   ```bash
   git clone https://github.com/ding113/claude-code-hub.git
   cd claude-code-hub
   cp .env.example .env
   ```

2. **修改配置文件**

   编辑 `.env` 文件，**必须修改** `ADMIN_TOKEN`（后台登录令牌）：

   ```bash
   # 必须修改此项！
   ADMIN_TOKEN=your-secure-token-here

   # Docker Compose 默认配置（通常无需修改）
   DSN=postgres://postgres:postgres@postgres:5432/claude_code_hub
   REDIS_URL=redis://redis:6379
   ```

3. **启动服务**

   ```bash
   docker compose up -d
   ```

   查看启动状态：

   ```bash
   docker compose ps
   docker compose logs -f app
   ```

### 访问应用

启动成功后：

- **管理后台**：`http://localhost:23000`（使用 `.env` 中的 `ADMIN_TOKEN` 登录）
- **API 文档（Scalar UI）**：`http://localhost:23000/api/actions/scalar`
- **API 文档（Swagger UI）**：`http://localhost:23000/api/actions/docs`
- **公开状态 API**：[docs/public-status-api.md](docs/public-status-api.md)
- **API 认证指南**：[docs/api-authentication-guide.md](docs/api-authentication-guide.md)
- **HTTP 压缩与 Codex 配置**：[docs/http-compression.md](docs/http-compression.md)

> 💡 **提示**：
> - 如需修改端口，请编辑 `docker-compose.yml` 中的 `ports` 配置。
> - 如需通过脚本或编程调用 API，请参考 [API 认证指南](docs/api-authentication-guide.md)。
> - 如需接入无需认证的公开状态接口，请参考 [Public Status API](docs/public-status-api.md)。

## 🖼️ 界面预览 Screenshots

| 功能       | 截图                                                 | 说明                                                                              |
| ---------- | ---------------------------------------------------- | --------------------------------------------------------------------------------- |
| 仪表盘     | ![Dashboard](public/readme/首页.png)                 | 汇总调用量、成本、活跃 Session 与时间分布，实时洞察整体使用情况。                 |
| 供应商管理 | ![Provider Management](public/readme/供应商管理.png) | 为每个供应商配置权重、成本系数、并发限制、代理及模型重定向，实现精细调度。        |
| 日志与审计 | ![Logs](public/readme/日志.png)                      | 统一查询请求日志，支持时间/用户/供应商/模型筛选，查看 Token、成本与缓冲命中情况。 |
| 排行榜     | ![Leaderboard](public/readme/排行榜.png)             | 按用户统计请求数、Token 与成本，用于费用分摊与用量治理。                          |

## 🏗️ 架构说明 Architecture

### 高层架构

```
客户端 / CLI / 第三方系统
        │
        ▼
cch-gateway (Go：公开端口、请求体解码与暂存、按优先级/权重选择供应商、上游连接、流式直出)
        │  容器内私有 Unix socket
        ▼
Next.js 16 App Router + Hono Proxy Pipeline (认证 → Session 分配 → 限流 → 可用供应商筛选 → 计费与日志)
        │
多供应商 (Claude / OpenAI / Gemini / 第三方) + PostgreSQL + Redis
```

- **网关层**：`gateway/` 中的 `cch-gateway` 是容器主进程，负责对外端口并拉起 Node；只持有处理中的请求体与响应流，不读写数据库和 Redis。详见 [gateway/README.md](gateway/README.md)。
- **App 层**：`src/app` 中的 dashboard、settings、api actions，提供 UI 与内部 API。
- **Proxy 核心**：`src/app/v1/_lib/proxy-handler.ts` 串联 Auth、SessionGuard、RateLimitGuard、ProviderResolver、Forwarder、ResponseHandler。
- **业务逻辑**：`src/lib` 存放限流、Session、熔断器、代理、price-sync；`src/repository` 封装 Drizzle ORM 查询。
- **文档体系**：`src/app/api/actions/[...route]/route.ts` 自动注册 Action → OpenAPI 端点。

### 数据流与组件

1. **入口**：请求携带 API Key 命中 Next.js API Route → `ProxyAuthenticator` 校验身份。
2. **上下文管理**：`SessionManager` 从 Redis 读取 5 分钟缓存，控制并发并记录决策链。
3. **限流**：`RateLimitService` 使用 Lua 脚本原子写入 RPM/金额/并发指标，Redis 不可用则 Fail-Open 降级。
4. **调度**：`ProviderResolver` 根据分组、熔断状态与 Session 复用策略筛选可用供应商，再由 `cch-gateway` 按优先级与权重（手动策略，含义与以往一致）选出一个，至多 3 次重试。
5. **转发与响应处理**：上游连接与流式响应由 `cch-gateway` 完成，客户端断开后仍按原有的断开后计量规则继续读取上游，以记录用量与费用；`ProxyResponseHandler` 负责响应检查、日志与计费并保留端点原生格式，支持代理与模型重定向。
6. **监控**：日志、排行榜、价格表等 UI 通过 `repository` 查询 PostgreSQL，以小时级聚合呈现指标。

## 🚢 部署指南 Deployment

### 🐳 Docker Compose（✨ 推荐方式，开箱即用）

Docker Compose 是**首选部署方式**，自动配置数据库、Redis 和应用服务，无需手动安装依赖，适合生产环境快速部署。

1. 准备 `.env`（参考 `.env.example`）；确认 `DSN` 与 `REDIS_URL` 指向 Compose 内的服务。
2. 启动：
   ```bash
   docker compose up -d
   ```
3. 查看日志与状态：
   ```bash
   docker compose logs -f app
   docker compose ps
   ```
4. 升级：
   ```bash
   docker compose pull && docker compose up -d
   ```
   若需停止并清理，执行 `docker compose down`.

#### 从 0.9.8 升级到 0.10.0

0.10.0 起镜像内置 Go 网关 `cch-gateway`，由它监听容器的 3000 端口并在容器内拉起原有的 Node 服务（`node cluster.js`，多进程 worker 规则不变）。升级时无需改动：

- `docker-compose.yaml`、`.env`、端口与健康检查保持不变，直接 `docker compose pull && docker compose up -d`。
- 没有数据库迁移，也没有新增或移除的配置项；Redis 数据结构不变。
- 供应商的分组、优先级与权重（包括权重 `0`）含义不变，路由仍为手动策略。
- 容器启动后、Node 就绪前，请求会收到 `503`（`service_unavailable_error`）；健康检查通过后即正常服务。

如需回滚，先在 0.10.0 中把已启用 `persistent` 覆写的 Codex 供应商恢复为原有推理等级或「不覆写（跟随客户端）」。0.9.8 不会补齐持续推理所需的时限和 `clock` 工具。再把 `docker-compose.yaml` 中 app 的镜像改为 `ghcr.io/ding113/claude-code-hub:v0.9.8`，执行 `docker compose up -d`，保留数据库和 Redis 数据。网关的进程模型、内存与临时文件、当前限制等细节见 [gateway/README.md](gateway/README.md)。

### ☸️ Kubernetes / k3s（生产 / 多节点 / 高可用）

项目提供 **k3s 与标准 Kubernetes 双兼容**的一键部署脚本 `scripts/deploy-k8s.sh` 与运维 CLI `scripts/cch`，覆盖 HPA 自动扩缩容、PodDisruptionBudget、NetworkPolicy、滚动升级带自动回滚、定时备份等生产需求。

最简命令（本机无集群时会提示自动安装 k3s）：

```bash
git clone https://github.com/ding113/claude-code-hub.git
cd claude-code-hub
bash scripts/deploy-k8s.sh --install-k3s -y
```

带域名的标准 K8s 部署：

```bash
bash scripts/deploy-k8s.sh \
  --ingress-host hub.example.com \
  --ingress-class nginx \
  --storage-class standard \
  -y
```

部署完成后使用 `cch` 管理运行时：

```bash
cch status            # 查看 Pod / HPA / 资源
cch update            # 拉新镜像 + 自动迁移 + 滚动更新（失败自动回滚）
cch backup            # 备份 PostgreSQL
cch info              # 显示访问地址 + Admin Token
cch doctor            # 诊断集群与部署状态
```

完整参数、占位符说明、云厂商 StorageClass 对照、故障排查等详见：**[docs/k8s-deployment.md](docs/k8s-deployment.md)**。

### 本地开发（dev 工具链）

1. 进入 `dev/` 目录：`cd dev`.
2. `make dev` 一键启动 PostgreSQL + Redis + bun dev。
3. 常用命令：
   - `make db`：仅启动数据库与 Redis
   - `make logs` / `make logs-app`：快速查看服务日志
   - `make clean` / `make reset`：清理或重置环境
4. 推荐使用 `make migrate`、`make db-shell` 处理数据库变更。

### 手动部署（bun build + start）

1. 安装依赖并构建：
   ```bash
   bun install
   bun run build      # 自动复制 VERSION
   ```
2. 设置环境变量（建议通过系统服务或 PM2 注入），确保数据库、Redis 可访问。
3. 启动生产服务器：
   ```bash
   NODE_ENV=production HOSTNAME=0.0.0.0 PORT=3000 bun run start
   ```
   `bun run start` 会先用 Go（≥ 1.27.5）构建 `.next/cch-gateway`，再以 `./.next/cch-gateway node cluster.js` 启动，仅支持 Linux/macOS 等类 Unix 系统；若 `/tmp` 是 tmpfs（如 Debian 13、Fedora、Arch），大请求体会自动暂存到 `/var/tmp/cch-spool`，也可用 `CCH_MEMORY_SPILL_DIR` 指定其他真实磁盘目录；请让进程管理器停止整个进程组，确保 Node 随网关一起退出。没有 Go 或在原生 Windows 上，可用 `bun run start:node` 直接运行 `node cluster.js`（不含网关，行为与 0.9.8 相同）。`bun run dev` 不受影响。
4. 注意：首次运行可开启 `AUTO_MIGRATE=true` 自动迁移，生产环境完成后建议改为 `false` 并使用 Drizzle CLI 手动管理。

## ⚙️ 配置说明 Configuration

| 变量                                       | 默认值                   | 说明与建议                                                                   |
| ------------------------------------------ | ------------------------ | ---------------------------------------------------------------------------- |
| `ADMIN_TOKEN`                              | `change-me`              | 后台登录令牌，部署前必须修改。                                               |
| `DSN`                                      | -                        | PostgreSQL 连接串，如 `postgres://user:pass@host:5432/db`.                   |
| `DB_POOL_MAX`                              | 生产环境 `20` / 开发 `10` | PostgreSQL 连接池上限（每进程）；高并发可提高，k8s 多副本需结合 `max_connections` 分摊。 |
| `DB_POOL_IDLE_TIMEOUT`                     | `20`                     | 空闲连接回收（秒）；避免连接长期占用。                                       |
| `DB_POOL_CONNECT_TIMEOUT`                  | `10`                     | 建立连接超时（秒）；避免网络异常时卡住连接获取。                             |
| `MESSAGE_REQUEST_WRITE_MODE`               | `async`                  | 请求日志写入模式：`async` 异步批量（默认）；`sync` 同步写入（更实时但更慢）。 |
| `MESSAGE_REQUEST_ASYNC_FLUSH_INTERVAL_MS`  | `250`                    | 异步批量写入 flush 间隔（毫秒）。                                            |
| `MESSAGE_REQUEST_ASYNC_BATCH_SIZE`         | `200`                    | 单次批量写入最大条数（避免单条 SQL 过大）。                                  |
| `MESSAGE_REQUEST_ASYNC_MAX_PENDING`        | `5000`                   | 内存队列上限（防止 DB 异常时无限增长；超限将丢弃最旧更新并告警）。           |
| `AUTO_MIGRATE`                             | `true`                   | 启动时自动执行 Drizzle 迁移；生产环境可关闭以人工控制。                      |
| `REDIS_URL`                                | `redis://localhost:6379` | Redis 地址，支持 `rediss://` 用于 TLS。                                      |
| `REDIS_TLS_REJECT_UNAUTHORIZED`            | `true`                   | 是否验证 Redis TLS 证书；设为 `false` 可跳过验证（用于自签/共享证书）。      |
| `ENABLE_RATE_LIMIT`                        | `true`                   | 控制多维限流开关；Fail-Open 策略在 Redis 不可用时自动降级。                  |
| `ENABLE_API_KEY_VACUUM_FILTER`             | `true`                   | 是否启用 API Key 真空过滤器（仅负向短路无效 key；可设为 `false/0` 关闭用于排查/节省内存）。 |
| `ENABLE_API_KEY_REDIS_CACHE`               | `true`                   | 是否启用 API Key 鉴权 Redis 缓存（需 Redis 可用；异常自动回落到 DB）。       |
| `API_KEY_AUTH_CACHE_TTL_SECONDS`           | `60`                     | API Key 鉴权缓存 TTL（秒，默认 60，最大 3600）。                              |
| `AUTH_SESSION_TTL_SECONDS`                 | `604800`                 | Web UI 登录态 TTL（秒，默认 7 天）；`ADMIN_TOKEN` opaque 登录的签名 cookie 也使用该值。降低该值会按签发时间收紧已签发 admin 签名 cookie 的剩余寿命，且不会延长其原始 `exp`。 |
| `SESSION_TTL`                              | `300`                    | 代理请求上下文缓存时间（秒），影响供应商复用策略；不控制 Web UI 登录态。       |
| `ENABLE_SECURE_COOKIES`                    | `true`                   | 仅 HTTPS 场景能设置 Secure Cookie；HTTP 访问（非 localhost）需改为 `false`。 |
| `ENABLE_CIRCUIT_BREAKER_ON_NETWORK_ERRORS` | `false`                  | 是否将网络错误计入熔断器；开启后能更激进地阻断异常线路。                     |
| `APP_PORT`                                 | `23000`                  | 生产端口，可被容器或进程管理器覆盖。                                         |
| `APP_URL`                                  | 空                       | 设置后 OpenAPI 文档 `servers` 将展示正确域名/端口。                          |
| `API_TEST_TIMEOUT_MS`                      | `15000`                  | 供应商 API 测试超时时间（毫秒，范围 5000-120000），跨境网络可适当提高。      |

> 布尔变量支持 `true/false` 或 `1/0`；在 `.env` 文件里写成带引号形式也没问题（dotenv 会解析并去掉引号）。更多字段参考 `.env.example`。
>
> `cch-gateway` 同样读取请求体大小限制、大请求体暂存目录与上游超时等变量，默认值与 0.9.8 一致，说明见 [gateway/README.md](gateway/README.md#configuration)。

## ❓ FAQ

1. **数据库连接失败怎么办？**
   - 确认 `DSN` 格式与凭据无误；Docker 场景下使用服务名（如 `postgres:5432`）。
   - 查看 `docker compose ps` 或本地 PostgreSQL 状态，必要时通过 `make db-shell` 诊断。

2. **Redis 离线会影响服务吗？**
   - 平台采用 Fail-Open 策略：限流与会话统计会降级，但请求仍会继续；建议监控日志中的 Redis Error 并尽快恢复。

3. **熔断器持续打开如何排查？**
   - 查看日志中的 `[CircuitBreaker]` 记录，确认是否由于 4xx/5xx 或网络错误导致。
   - 在管理后台检查供应商健康状态，等待 30 分钟或重启应用重置状态。

4. **提示“无可用供应商”该怎么办？**
   - 检查供应商是否启用、权重/优先级设置合理，以及是否达到并发/金额限制。
   - 查看决策链日志，确认是否被熔断或代理失败导致。

5. **代理配置失败？**
   - 确认 URL 含协议前缀（`http://`、`socks5://` 等），并使用后台“测试连接”按钮验证。
   - 若启用降级策略（`proxy_fallback_to_direct`），请在日志中确认是否已自动切换至直连。

## 🤝 贡献指南 Contributing

欢迎通过 Issue / PR 参与开发，提交前请阅读 [CONTRIBUTING.md](CONTRIBUTING.md)，遵循双语目录、分支命名和 Conventional Commits 规则。

## 🌐 致谢 Acknowledgments

项目基于 [zsio/claude-code-hub](https://github.com/zsio/claude-code-hub) 深度改进，OpenAI 兼容层参考 [router-for-me/CLIProxyAPI](https://github.com/router-for-me/CLIProxyAPI)，供应商检测功能参考 [prehisle/relay-pulse](https://github.com/prehisle/relay-pulse)。感谢原作者及社区贡献者！

## ⭐ Star History

[![Star History Chart](https://api.star-history.com/svg?repos=ding113/claude-code-hub&type=Date)](https://star-history.com/#ding113/claude-code-hub&Date)

## 📜 许可证 License

本项目采用 [MIT License](LICENSE)，可自由使用与二次开发，仍需遵守条款并保留致谢信息。

---

<sub>CC Hub 并非 Anthropic 官方项目，与其无任何关联。Claude Code、Claude 等均属 Anthropic 公司的商标。</sub>
