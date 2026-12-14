# Routing E2E, upgrade and load harness

Black-box checks for the claude-code-hub data plane. The same suite runs
against any image (for example the published `v0.9.8` baseline and a locally
built candidate), so results are directly comparable.

Everything runs locally:

- Each stack is an isolated Docker Compose project made from a byte-identical
  copy of the repository `docker-compose.yaml` plus `stack/override.yaml`. The
  overlay only sets the app image, binds ports to `127.0.0.1`, and adds a mock
  upstream. A passing run therefore also shows the shipped compose file works
  unchanged.
- State, secrets and results live in `~/.cache/cch-routing-e2e/<stack>/`
  (override with `CCH_E2E_HOME`), never in the repository.
- No real LLM provider is contacted. `cmd/mockupstream` emulates Anthropic
  Messages, OpenAI Chat Completions, OpenAI Responses (HTTP and WebSocket) and
  Gemini generateContent, with scripted latency, chunking, stalls, drops,
  errors and token usage.

Requirements: Docker with Compose v2.24.4+, Go 1.26+, `jq`, `openssl`.

The `bench` command also requires a local Linux Docker engine with readable host PID and cgroup v2 counters. It checks these before warmup.

## Layout

| Path | Purpose |
|---|---|
| `run.sh` | Stack lifecycle and entry points |
| `stack/override.yaml` | Test overlay (image, loopback ports, mock, loadgen) |
| `stack/override.load.yaml` | Fixed CPU/memory envelope for load runs |
| `cmd/mockupstream` | Scriptable upstream mock (data + control listeners) |
| `cmd/loadgen` | Seeds a load world and drives sustained traffic |
| `cmd/cgsample` | Samples the app container's cgroup memory/CPU on the host |
| `cmd/benchreport` | Markdown comparison of bench results of two stacks |
| `cmd/obsdiff` | Diff of E2E edge-case observations of two runs |
| `e2e/` | Black-box test suite (`go test`, skips without a stack) |
| `internal/` | Mock, SSE reader, management API client, load and cgroup helpers |

## Functional suite

```bash
./run.sh up base ghcr.io/ding113/claude-code-hub:v0.9.8 23180 23190
./run.sh e2e base            # all tests; add -run <regexp> -v as needed
```

Candidate checks are on by default, including for local builds with an old
version number. The published `ghcr.io/ding113/claude-code-hub:v0.9.8` image
uses baseline checks. For a local copy of the old image, run
`CCH_E2E_TARGET=baseline ./run.sh e2e base`. You can also force
`CCH_E2E_TARGET=candidate` for an image with a custom tag.

The suite seeds its own providers, users and keys in a unique provider group
per test, so it can run repeatedly against the same stack and tests run in
parallel. It covers native format routing (and that formats never cross
provider types), the manual priority/weight strategy including weight 0 and
group priorities, sticky sessions, failover and circuit breaking, model
redirects and allowlists, authentication and key state, RPM, cost windows,
concurrent sessions, sensitive words, request filters, error rules, streaming
faults (drop, slow first byte, idle stall, client disconnect), byte-exact
stream integrity in every format, the streaming hedge, metering of streams
whose client disconnected (early in a long stream, in the middle of an SSE
event before and after the stream is committed, or after holding the
connection open without reading), usage and cost accounting, health probes,
large and gzip request bodies, policy enforcement at the inline/referenced body size
boundary (plain and gzip), forged internal headers, four chained Responses
turns over one WebSocket, and stored session debug artifacts (request and
response, redaction included) normalized for cross-version comparison.

Edge behavior that is not a fixed contract (for example the exact status after
an upstream stall) is recorded as observations in
`results/observations-<ts>.jsonl`. Compare two runs with:

```bash
go run ./cmd/obsdiff <a.jsonl> <b.jsonl>
```

The gateway closes a client that stops reading a stream after
`FETCH_BODY_TIMEOUT` (default 10 minutes). `TestStalledReaderMetering` asserts
that deadline only on a stack configured with a short one, because other tests
depend on the default upstream timeout:

```bash
CCH_E2E_APP_ENV="FETCH_BODY_TIMEOUT=30000" ./run.sh up short <image> 23182 23192
./run.sh e2e short -run TestStalledReaderMetering -v
```

To check stream replay with limited memory and disk space, use a separate
0.10.0 stack. A 512 KiB event spills and replays, a 2 MiB event returns 429
without retrying or penalizing the provider, and another 512 KiB event must
succeed with the original token counts.

```bash
CCH_E2E_APP_ENV="STREAM_GATE_GLOBAL_PREBUFFER_BYTE_CAP=131072 CCH_MEMORY_SPILL_MAX_BYTES=1048576 CCH_MULTICORE_MODE=off" ./run.sh up prefix <image> 23183 23193
CCH_E2E_PREFIX_CAPACITY=1 ./run.sh e2e prefix -run TestStreamPrefixCapacity -v
```

## Upgrade continuity

```bash
./run.sh upgrade upg ghcr.io/ding113/claude-code-hub:v0.9.8 <candidate-image> 23182 23192 --rollback
```

Seeds data on the old image (sticky session, partly spent 5h quota, request
filter, usage history), swaps only the app image while keeping the database,
Redis data and compose file, then checks that history, the sticky binding,
quota counters, configuration and new writes all continue. `--rollback` swaps
back to the old image, checks that its exhausted quota is still enforced,
reads the recorded usage IDs and uses a key created by the new version.

## Load

```bash
./run.sh bench base streams-1000 -c 1000 -d 120s -ramp 30s -stream -chunks 60 -interval 1000
./run.sh bench base short-c256 -c 256 -d 45s
./run.sh bench base large-5mib-c32 -c 32 -d 60s -body-bytes 5242880
go run ./cmd/benchreport -a ~/.cache/cch-routing-e2e/base/results -b ~/.cache/cch-routing-e2e/cand/results
```

`bench` recreates the app container under the envelope in
`stack/override.load.yaml` (default 4 CPUs, 4 GiB, pinned cores), warms it up,
runs `loadgen` inside the stack network, and samples the container's cgroup
memory, CPU and per-process RSS (Go gateway vs Node) from the host. It also checks accounting: every request the
client saw succeed must have a finished request row with tokens and cost (rows
are matched by a per-run User-Agent tag). The harness allows up to 60 seconds
for asynchronous writes, saves the final counts in the benchmark result, and
exits with an error if accounting is incomplete. `e2e` switches a stack back from
bench mode and rebuilds/restarts the mock when its source changed. Upstream timing is scripted, so the reported
overhead is the gateway's own added latency. Run baseline and candidate on the
same host with the same envelope; other load on the host affects absolute
numbers, so compare runs taken close together.

## Cleanup

```bash
./run.sh down base --purge
```
