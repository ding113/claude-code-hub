# cch-gateway

`cch-gateway` is the Go front process shipped in the CCH image since 0.10.0. It owns the public HTTP port, runs the existing Node server (`node cluster.js`) as a child process, and takes the byte-heavy part of each proxy request off the Node event loop: reading and decoding the request body, picking a provider from the eligible candidates, the upstream connection, and relaying the response stream. Routing decisions use [`github.com/CCH-HQ/llm-routing-core`](https://github.com/CCH-HQ/llm-routing-core) (MIT).

Nothing changes for operators of the Docker image: same `docker-compose.yaml`, same port, same settings, same provider configuration.

## Process model

The image runs `cch-gateway node cluster.js`:

1. The gateway creates a private directory (mode `0700`) under the system temp directory with two Unix sockets: `core` (gateway control API, mode `0600`) and `node` (Node HTTP server).
2. It opens the public listener on `HOSTNAME:PORT` (defaults `0.0.0.0` and `3000` in production) before Node starts.
3. It starts `node cluster.js` with `CCH_ROUTING_SOCKET` and `CCH_CONTROL_SOCKET` set. Node listens only on the `node` socket; it no longer binds a TCP port in this mode.
4. `cluster.js` starts the same number of workers as before, following the existing `CCH_MULTICORE_*` settings. All workers serve the same socket.

Until Node is ready, the public port answers `503` with error type `service_unavailable_error`. The compose health check (`/api/actions/health` on the public port) turns healthy once Node serves requests.

Lifecycle:

- If the Node process exits while the gateway is running, the gateway exits with status 1 and the container restart policy starts both again. The gateway never restarts Node itself; `cluster.js` still restarts crashed workers as before.
- On `SIGTERM` or `SIGINT` the gateway stops accepting new public connections, sends `SIGTERM` to Node, and keeps in-flight requests running while Node drains with its existing settings (`SHUTDOWN_*`, `CCH_MULTICORE_SHUTDOWN_TIMEOUT_MS`). Node is killed only if it is still running 2 s after the longer of `SHUTDOWN_HARD_EXIT_MS` and `CCH_MULTICORE_SHUTDOWN_TIMEOUT_MS`. The private socket directory is removed on exit.
- Under Docker the container's stop timeout still applies, as in 0.9.8: `docker compose stop` waits 10 s by default before killing the container.

## Who owns what

| Gateway (Go, `gateway/`)                                                    | Node (TypeScript, `src/`)                                                                  |
| --------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------ |
| Public listener; strips client-supplied internal `x-cch-*` headers          | Web UI, management API (`/api/*`), Responses WebSocket                                      |
| Request body decoding (gzip, deflate, br, zstd) and storage                 | Auth, users and keys, RPM, cost and concurrent-session limits                               |
| Weighted pick among the providers Node marked eligible                      | Eligibility: groups, priority, model allowlists and redirects, circuit breaker, stickiness |
| Upstream HTTP/1.1 and HTTP/2 connections and their timeouts                 | Sensitive words, request filters, error rules, format checks                                |
| SSE relay to the client, stream repair, usage audit of the stream           | Sessions, replay, request logs, usage and billing, decision chain                          |

All persistent and shared state (PostgreSQL, Redis, circuit state, sessions, quotas) stays in Node, exactly where 0.9.8 keeps it. The gateway holds only in-flight request bodies and response streams; it writes nothing to the database or Redis.

### Provider selection

Routing stays manual. Node filters providers exactly as in 0.9.8 (group, enabled state, model support, circuit breaker, schedule, limits, session reuse) and sends the remaining candidates with their `priority` and `weight` to the gateway, which picks with llm-routing-core's manual strategy: the best priority tier first, weighted random inside the tier. Existing priorities, weights (including `0`) and group overrides keep their meaning. Without the gateway (`bun run start:node`, `bun run dev`) Node uses its own selector with the same rules.

### Request paths

The gateway takes these requests through its own path:

- `POST /v1/messages`, `/v1/messages/count_tokens`
- `POST /v1/responses`, `/v1/responses/compact`
- `POST /v1/chat/completions`, `/v1/embeddings`
- `POST /v1beta/models/{model}:{method}`

with a JSON content type (or none) and content encoding `identity`, `gzip`, `x-gzip`, `deflate`, `br` or `zstd`. Every other request (UI, `/api/*`, `GET /v1/models`, WebSocket upgrades, multipart uploads) is passed to Node unchanged.

Some requests keep their 0.9.8 behaviour on the Node side for exact compatibility:

- Requests to providers with an HTTP/SOCKS proxy URL are forwarded by Node itself.
- Streams for WebSocket clients and for the raw-passthrough endpoints (`/v1/messages/count_tokens`, `/v1/responses/compact`) are relayed through Node instead of being handed to the client by the gateway.
- Bodies the gateway does not project (invalid or duplicate-key JSON, Responses shorthand input, other uncommon shapes) are parsed by Node from the full body.

## Memory and temporary files

- Clients have five minutes to finish sending a request, matching the Node server in 0.9.8. An unfinished upload releases its reserved space on timeout. This deadline ends when the request has been read, so responses can stream for longer.
- The gateway accepts up to 1,024 nested JSON objects and arrays. Deeper requests receive a 400 before either process walks the document. This limit does not restrict the number of messages or tools.
- Upload buffers, decoder workspaces and JSON indexes share a 128 MiB limit across the gateway. A smaller explicit `CCH_MEMORY_BUDGET_BYTES` also lowers this limit. Concurrent uploads reserve bytes as buffers grow and return them when the upload is stored or delivered to Node. Exhaustion returns a local `429`.
- Request bodies up to 128 KiB stay in memory and travel inline to Node. Larger bodies are written to an unlinked temporary file (mode `0600`) in the spool directory (`CCH_MEMORY_SPILL_DIR`, default `<tmpdir>/cch-spool`), mapped read-only, and released when the last reader finishes. For these bodies Node asks the gateway for the fields its checks need and fetches the full bytes only when a check needs them. When materializing such a body, Node reads the original spool into its admitted buffer without writing another temporary file.
- The gateway owns the one disk budget for the container: at most `CCH_MEMORY_SPILL_MAX_BYTES` (default 8 GiB) and at most 10% of the free space on the spool filesystem, as in 0.9.8. When Node needs to spool on its own path, it reserves space from the gateway and holds it until the file is removed or the worker exits. A request that would exceed the budget gets `429`.
- For compressed bodies, `MAX_COMPRESSED_REQUEST_BYTES` and `MAX_DECOMPRESSED_REQUEST_BYTES` each default to 100 MiB, as in 0.9.8. These limits do not apply to uncompressed requests. The gateway's JSON parser uses signed 32-bit offsets, so each decoded document can contain at most 2,147,483,647 bytes. Larger requests receive `413`. The shared storage budget can run out sooner.
- The spool directory should be on a real disk. If `CCH_MEMORY_SPILL_DIR` is not set and the system temp directory is a `tmpfs` (the default `/tmp` on Debian 13, Fedora and Arch, for example), the gateway uses `/var/tmp/cch-spool` instead. If the spool directory is still memory-backed (`tmpfs` or `ramfs`), spilling is refused with a warning and a local `429`. An unusable `CCH_MEMORY_SPILL_DIR` or an exhausted budget returns `429`.

## Streaming, client disconnects and billing

- For a successful (`200`) `text/event-stream` response, the gateway decodes zstd, Brotli or gzip if present. Node checks the opening chunks before committing the response. The gateway then sends the stream directly to the client using the negotiated encoding and flushes each write. Node receives an uncompressed copy for metering and replay. Other encodings bypass direct delivery. See [HTTP compression](../docs/http-compression.md).
- All direct streams share one memory budget for bytes held until those checks finish. It defaults to 256 MiB. On exhaustion the gateway writes subsequent chunks to an unlinked file under the same disk budget as request bodies. It preserves the original read boundaries for stream repair and releases the reservation after replay, rejection or cancellation. If disk space also runs out, the request returns `429` without retrying or recording a provider failure.
- If the client leaves before Node accepts the stream, Node cancels the pending attempt. After acceptance, the gateway keeps reading for metering, even if the client leaves before receiving the response headers. An active replay can continue for up to `REPLAY_MAX_DETACHED_MS` (default 5 minutes). If a worker cannot fit the maximum replay size in its share of the detached budget, the gateway reduces the size limit for that detached response. If the response exceeds the limit or the worker cannot admit it, the gateway falls back to metering. Metering-only reads end within 60 seconds of disconnection, including when replay becomes inactive. The shared `DETACHED_STREAM_*` budgets, configured provider idle timeout and `FETCH_BODY_TIMEOUT` still apply.
- A client that stays connected but stops reading is disconnected once no write to it makes progress for `FETCH_BODY_TIMEOUT`; Node's copy keeps going under the same detached-stream policy. If Node itself falls behind, the gateway slows its reads from the upstream instead of dropping data, so billing stays exact.
- The gateway reports its stream-repair audit to Node at the end of each stream. Truncated upstream streams are recorded with partial usage, as before.
- Hedged requests: Node decides and starts each attempt; the gateway runs one upstream attempt per call. Loser draining (`HEDGE_LOSER_DRAIN_TIMEOUT_MS`) and billing behave as in 0.9.8.

## Configuration

No new settings are required. The gateway reads:

| Variable                         | Default                                     | Meaning                                                       |
| -------------------------------- | ------------------------------------------- | ------------------------------------------------------------- |
| `HOSTNAME`                       | `0.0.0.0`                                   | Public listen address                                         |
| `PORT`                           | `3000` when `NODE_ENV=production`, else `13500` | Public listen port                                        |
| `MAX_DECOMPRESSED_REQUEST_BYTES` | `104857600`                                 | Decoded size limit for compressed request bodies              |
| `MAX_COMPRESSED_REQUEST_BYTES`   | same as decoded limit                       | Wire size limit for compressed request bodies                 |
| `CCH_MEMORY_SPILL_DIR`           | `<tmpdir>/cch-spool`, or `/var/tmp/cch-spool` when `<tmpdir>` is a `tmpfs` | Spool directory shared by the gateway and Node; use a real disk |
| `CCH_MEMORY_SPILL_MAX_BYTES`     | `8589934592`                                | Disk budget for the whole container, also capped at 10% of free space |
| `STREAM_GATE_GLOBAL_PREBUFFER_BYTE_CAP` | `268435456`                           | Memory for pending direct stream prefixes across all Node workers |
| `FETCH_CONNECT_TIMEOUT`          | `30000`                                     | Upstream connect and TLS handshake timeout (ms)               |
| `FETCH_HEADERS_TIMEOUT`          | `600000`                                    | Upstream response header timeout (ms)                         |
| `FETCH_BODY_TIMEOUT`             | `600000`                                    | Upstream body inactivity timeout per read, and how long a stream write to a client may make no progress (ms; `0` disables both) |

Invalid values fall back to the default. The gateway sets `CCH_ROUTING_SOCKET` and `CCH_CONTROL_SOCKET` for Node; do not set them yourself. All other variables are passed through to Node unchanged.

## Running without Docker

- `bun run start` builds the gateway (`go build -C gateway ... -o .next/cch-gateway`) and runs `./.next/cch-gateway node cluster.js`. It needs Go 1.27.5 or newer and a Unix-like OS. Set `NODE_ENV=production` and, if needed, `HOSTNAME`, `PORT` and `CCH_MEMORY_SPILL_DIR` (see above). Use a process manager that stops the whole process group, so Node is stopped together with the gateway.
- `bun run start:node` runs `node cluster.js` directly, without the gateway, the same way 0.9.8 did. Use it on native Windows or where Go is not available.
- `bun run dev` is unchanged and runs Node only.

## Upgrade from 0.9.8 and rollback

- There is no database migration, no new or removed setting, and no change to Redis keys or to `docker-compose.yaml`. Upgrade with `docker compose pull && docker compose up -d`.
- Health probes and reverse proxies keep pointing at the same port; it is now served by the gateway.
- Before rolling back, restore the previous reasoning effort or the client setting for any Codex provider with a `persistent` override. Version 0.9.8 does not add the required deadline or `clock` tool. Then set the app image back to the 0.9.8 tag and run `docker compose up -d`. Keep the database and Redis data.
- If you start CCH with your own command instead of the image's default, replace `node cluster.js` with `cch-gateway node cluster.js` (or keep `node cluster.js` to run without the gateway).

## Current limitations

- The gateway runs on Unix only. Native Windows uses `bun run start:node`.
- The gateway has no request concurrency cap of its own. Load is bounded by the existing Node controls: rate limits, concurrent-session limits, database pool admission and detached-stream budgets.
- The Responses WebSocket and requests through provider proxies are forwarded by Node, so they do not get the gateway's memory and throughput gains.
- When sensitive words or body-scope request filters are configured, Node parses every request body larger than 128 KiB in full to check it, so those deployments keep part of the 0.9.8 memory cost for large requests.

## Development

```bash
cd gateway
go vet ./...
go test -race ./...
```

The black-box end-to-end, upgrade and load suite lives in [`scripts/routing-e2e`](../scripts/routing-e2e/README.md).
