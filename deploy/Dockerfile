# syntax=docker/dockerfile:1

FROM --platform=$BUILDPLATFORM golang:1.27.5-trixie AS gateway
WORKDIR /gateway
COPY gateway/go.mod gateway/go.sum ./
RUN go mod download
COPY gateway/ ./
ARG TARGETOS TARGETARCH
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -mod=readonly -trimpath -ldflags="-s -w" -o /cch-gateway .

# 构建阶段：使用真实 Node.js 执行 Next.js，Bun 仅负责包管理和 script 调度
FROM --platform=$BUILDPLATFORM oven/bun:1.4.3-debian AS bun-runtime

FROM --platform=$BUILDPLATFORM node:26.15.1-trixie-slim AS build-base
COPY --from=bun-runtime /usr/local/bin/bun /usr/local/bin/bun
WORKDIR /app

FROM build-base AS deps
COPY package.json ./
RUN bun install

FROM deps AS build
COPY . .

# 接收构建参数
ARG APP_VERSION=dev

# 设置为环境变量供 Next.js 使用
ENV NEXT_TELEMETRY_DISABLED=1
ENV NEXT_PUBLIC_APP_VERSION=$APP_VERSION

# 构建时需要的环境变量 (避免数据库初始化错误)
# 这些是占位符,实际运行时会被真实值覆盖
ENV DSN="postgres://placeholder:placeholder@localhost:5432/placeholder"
ENV REDIS_URL="redis://localhost:6379"
# 标记为 CI 环境，跳过 instrumentation.ts 中的数据库连接
ENV CI=true

RUN bun run build

# 运行阶段：使用 Node.js（避免 Bun 流式响应内存泄漏 Issue #18488）
# Node 版本下限见 package.json engines：undici 8 和入站请求体 zstd 解压要求 Node >= 22.19，
# CVE-2026-111497（Brotli 解码越界写入，入站 br 请求体在鉴权前解压）要求 22.23.4 / 24.22.1 / 26.12.1 及以上。
# CVE-2026-143945（V8 JSON 解析器 use-after-free，深度嵌套 JSON 可致崩溃/远程代码执行，
# try/catch 无法防护）要求 Node 26 >= 26.15.1；22.x / 24.x 不受影响。
# 固定到具体补丁版本，保证每个架构的镜像都包含该修复。
FROM node:26.15.1-trixie-slim AS runner
COPY --from=gateway /cch-gateway /usr/local/bin/cch-gateway
ARG APP_VERSION=dev
ENV NODE_ENV=production
ENV NEXT_PUBLIC_APP_VERSION=$APP_VERSION
ENV PORT=3000
ENV HOST=0.0.0.0
ENV HOSTNAME=0.0.0.0
WORKDIR /app

# 安装 PostgreSQL 18 客户端工具（用于数据库备份/恢复功能）和 curl（用于健康检查）
# node:26.15.1-trixie-slim 基于 Debian Trixie，默认只有 PostgreSQL 17.x
# 使用 PostgreSQL 官方仓库安装 18.x 以匹配 docker-compose 中的 postgres:18
RUN apt-get update && \
    apt-get install -y --no-install-recommends curl ca-certificates gnupg libzstd1 && \
    curl -fsSL https://www.postgresql.org/media/keys/ACCC4CF8.asc | gpg --dearmor -o /etc/apt/keyrings/pgdg.gpg && \
    echo "deb [signed-by=/etc/apt/keyrings/pgdg.gpg] https://apt.postgresql.org/pub/repos/apt trixie-pgdg main" > /etc/apt/sources.list.d/pgdg.list && \
    apt-get update && \
    apt-get install -y --no-install-recommends postgresql-client-18 && \
    apt-get purge -y --auto-remove gnupg && \
    rm -rf /var/lib/apt/lists/* /tmp/* /var/tmp/*

COPY --from=build --chown=node:node /app/public ./public
COPY --from=build --chown=node:node /app/drizzle ./drizzle
COPY --from=build --chown=node:node /app/messages ./messages
COPY --from=build --chown=node:node /app/VERSION ./VERSION
COPY --from=build --chown=node:node /app/.next/standalone ./
# Server Actions live inside .next/server; copy it or Next.js cannot resolve action IDs.
COPY --from=build --chown=node:node /app/.next/server ./.next/server
COPY --from=build --chown=node:node /app/.next/static ./.next/static

RUN mkdir -p /app/reports && chown node:node /app/reports

USER node
EXPOSE 3000

CMD ["cch-gateway", "node", "--report-on-fatalerror", "--report-uncaught-exception", "--report-exclude-env", "--report-directory=/app/reports", "cluster.js"]
