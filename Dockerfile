# syntax=docker/dockerfile:1

FROM --platform=$BUILDPLATFORM golang:1.27.5-trixie AS gateway
WORKDIR /gateway
COPY gateway/go.mod gateway/go.sum ./
RUN go mod download
COPY gateway/ ./
ARG TARGETOS TARGETARCH
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -mod=readonly -trimpath -ldflags="-s -w" -o /cch-gateway .

FROM oven/bun:1.4.3-debian AS deps
WORKDIR /app
COPY package.json ./
RUN bun install

FROM oven/bun:1.4.3-debian AS builder
WORKDIR /app
COPY --from=deps /app/node_modules ./node_modules
COPY . .
ENV NEXT_TELEMETRY_DISABLED=1
ENV CI=true
RUN --mount=type=cache,target=/app/.next/cache bun run build

FROM node:26.15.1-trixie-slim AS runner
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates libzstd1 \
    && rm -rf /var/lib/apt/lists/*
COPY --from=gateway /cch-gateway /usr/local/bin/cch-gateway
WORKDIR /app
ENV NODE_ENV=production
ENV PORT=3000
ENV HOSTNAME=0.0.0.0
EXPOSE 3000

# 关键：确保复制了所有必要的文件，特别是 drizzle 文件夹
COPY --from=builder /app/public ./public
COPY --from=builder /app/.next/standalone ./
COPY --from=builder /app/.next/static ./.next/static
COPY --from=builder /app/drizzle ./drizzle
COPY --from=builder /app/VERSION ./VERSION

# Node 诊断报告输出目录（issue #1147）
# 容器外通过 docker-compose volume 挂载到 ./data/reports 持久化
RUN mkdir -p /app/reports

# --report-on-fatalerror / --report-uncaught-exception：在 native 段错误或
# 未捕获异常时写出 JSON 诊断报告（包含原生堆栈、libuv 句柄、JS 堆等）
# --report-exclude-env：诊断报告不得持久化 ADMIN_TOKEN、DSN、Redis、Langfuse
# 与 Provider credentials 等运行时环境变量
# --report-directory：指向 /app/reports 以便挂卷持久化
CMD ["cch-gateway", "node", "--report-on-fatalerror", "--report-uncaught-exception", "--report-exclude-env", "--report-directory=/app/reports", "cluster.js"]
