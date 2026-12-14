#!/usr/bin/env bash
# Routing E2E / upgrade / load harness for claude-code-hub.
#
# Each stack is an isolated compose project built from a byte-identical copy of
# the repository docker-compose.yaml plus stack/override.yaml. State lives in
# $CCH_E2E_HOME/<name> (default ~/.cache/cch-routing-e2e/<name>), never in the
# repository. All published ports bind to 127.0.0.1.
#
# Usage:
#   run.sh up    <name> <image> <app_port> <mock_control_port>
#                (CCH_E2E_APP_ENV="KEY=VALUE ..." adds app settings to the stack's .env)
#   run.sh swap  <name> <image>          # replace the app image, keep data (upgrade/rollback)
#   run.sh upgrade <name> <from> <to> <app_port> <mock_port> [--rollback]
#   run.sh bench <name> <scenario> [loadgen run args]   # measured load run, fixed resources
#   run.sh env   <name>                  # print driver env (eval-able)
#   run.sh e2e   <name> [go test args]   # run the black-box suite against a stack
#   run.sh load  <name> [loadgen args]   # run loadgen inside the stack network
#   run.sh ps    <name>
#   run.sh logs  <name> [service]
#   run.sh down  <name> [--purge]        # --purge also deletes data
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$HERE/../.." && pwd)"
E2E_HOME="${CCH_E2E_HOME:-$HOME/.cache/cch-routing-e2e}"
BIN_DIR="$E2E_HOME/bin"

die() { echo "run.sh: $*" >&2; exit 1; }

stack_dir() {
  [[ "$1" =~ ^[a-z0-9][a-z0-9_-]*$ ]] || die "invalid stack name: $1"
  echo "$E2E_HOME/$1"
}

compose() {
  local name="$1"; shift
  local dir; dir="$(stack_dir "$name")"
  [[ -f "$dir/stack.env" ]] || die "stack $name not initialised ($dir)"
  set -a
  # shellcheck disable=SC1091
  . "$dir/stack.env"
  set +a
  local files=(-f "$dir/docker-compose.yaml" -f "$HERE/stack/override.yaml")
  if [[ "${CCH_E2E_LOAD_LIMITS:-0}" == "1" ]]; then
    files+=(-f "$HERE/stack/override.load.yaml")
  fi
  docker compose --project-directory "$dir" -p "cch-re-$name" "${files[@]}" "$@"
}

# Write the private world file as the user who owns the bind mount.
run_loadgen() {
  local name="$1"; shift
  compose "$name" --profile load run --rm --user "$(id -u):$(id -g)" "$@"
}

build_bins() {
  mkdir -p "$BIN_DIR" "$E2E_HOME/gotmp"
  (cd "$HERE" && GOTMPDIR="$E2E_HOME/gotmp" CGO_ENABLED=0 GOOS=linux \
    go build -trimpath -o "$BIN_DIR/" ./cmd/...)
}

random_hex() { openssl rand -hex "$1"; }

init_stack() {
  local name="$1" image="$2" app_port="$3" mock_port="$4"
  local dir; dir="$(stack_dir "$name")"
  mkdir -p "$dir/results"
  chmod 700 "$dir" "$dir/results"
  cp "$REPO_ROOT/docker-compose.yaml" "$dir/docker-compose.yaml"
  if [[ ! -f "$dir/.env" ]]; then
    umask 077
    cat >"$dir/.env" <<EOF
ADMIN_TOKEN=e2e-$(random_hex 16)
DB_USER=postgres
DB_PASSWORD=$(random_hex 16)
DB_NAME=claude_code_hub
ENABLE_SECURE_COOKIES=false
EOF
  fi
  # Extra app settings for a stack, e.g. CCH_E2E_APP_ENV="FETCH_BODY_TIMEOUT=30000".
  local kv
  for kv in ${CCH_E2E_APP_ENV:-}; do
    set_stack_var "$dir/.env" "${kv%%=*}" "${kv#*=}"
  done
  {
    printf 'CCH_E2E_IMAGE=%q\n' "$image"
    printf 'CCH_E2E_APP_PORT=%q\n' "$app_port"
    printf 'CCH_E2E_MOCK_CONTROL_PORT=%q\n' "$mock_port"
    printf 'CCH_E2E_BIN_DIR=%q\n' "$BIN_DIR"
    printf 'CCH_E2E_RESULTS_DIR=%q\n' "$dir/results"
    printf 'COMPOSE_SHA256=%q\n' "$(sha256sum "$REPO_ROOT/docker-compose.yaml" | cut -d' ' -f1)"
  } >"$dir/stack.env"
}

check_compose_unchanged() {
  local dir; dir="$(stack_dir "$1")"
  local want got
  want="$(sha256sum "$REPO_ROOT/docker-compose.yaml" | cut -d' ' -f1)"
  got="$(sha256sum "$dir/docker-compose.yaml" | cut -d' ' -f1)"
  [[ "$want" == "$got" ]] || die "stack compose copy differs from repository docker-compose.yaml"
}

set_stack_var() {
  local file="$1" key="$2" value="$3"
  if grep -q "^$key=" "$file"; then
    sed -i "s|^$key=.*|$key=$value|" "$file"
  else
    echo "$key=$value" >>"$file"
  fi
}

print_env() {
  local name="$1" dir; dir="$(stack_dir "$name")"
  # shellcheck disable=SC1091
  . "$dir/stack.env"
  local token; token="$(grep '^ADMIN_TOKEN=' "$dir/.env" | cut -d= -f2-)"
  echo "export CCH_E2E_BASE_URL=http://127.0.0.1:$CCH_E2E_APP_PORT"
  printf 'export CCH_E2E_ADMIN_TOKEN=%q\n' "$token"
  echo "export CCH_E2E_MOCK_CONTROL=http://127.0.0.1:$CCH_E2E_MOCK_CONTROL_PORT"
  echo "export CCH_E2E_MOCK_UPSTREAM=http://mock:8080"
  echo "export CCH_E2E_STACK=$name"
  printf 'export CCH_E2E_STACK_DIR=%q\n' "$dir"
  printf 'export CCH_E2E_IMAGE=%q\n' "$CCH_E2E_IMAGE"
  local body_timeout; body_timeout="$(grep '^FETCH_BODY_TIMEOUT=' "$dir/.env" | cut -d= -f2- || true)"
  echo "export CCH_E2E_FETCH_BODY_TIMEOUT_MS=${body_timeout:-600000}"
}

cmd="${1:-}"; shift || true
case "$cmd" in
  up)
    [[ $# -eq 4 ]] || die "usage: up <name> <image> <app_port> <mock_control_port>"
    build_bins
    init_stack "$@"
    check_compose_unchanged "$1"
    compose "$1" up -d --wait --wait-timeout 300
    ;;
  swap)
    [[ $# -eq 2 ]] || die "usage: swap <name> <image>"
    dir="$(stack_dir "$1")"
    check_compose_unchanged "$1"
    set_stack_var "$dir/stack.env" CCH_E2E_IMAGE "$2"
    compose "$1" up -d --wait --wait-timeout 300 app
    ;;
  env)
    [[ $# -eq 1 ]] || die "usage: env <name>"
    print_env "$1"
    ;;
  e2e)
    [[ $# -ge 1 ]] || die "usage: e2e <name> [go test args]"
    name="$1"; shift
    # Functional runs need the mock request log and no load envelope; undo
    # what a previous bench set (a no-op when nothing changed).
    dir="$(stack_dir "$name")"
    # Keep the running mock in step with the harness source.
    mock_before="$(sha256sum "$BIN_DIR/mockupstream" 2>/dev/null | cut -d' ' -f1 || true)"
    build_bins
    if [[ "$(sha256sum "$BIN_DIR/mockupstream" | cut -d' ' -f1)" != "$mock_before" ]]; then
      compose "$name" restart mock
    fi
    if grep -qE '^(CCH_E2E_LOAD_LIMITS=1|CCH_E2E_MOCK_RECORD=false)$' "$dir/stack.env"; then
      set_stack_var "$dir/stack.env" CCH_E2E_LOAD_LIMITS 0
      set_stack_var "$dir/stack.env" CCH_E2E_MOCK_RECORD true
      compose "$name" up -d --wait --wait-timeout 300
    fi
    eval "$(print_env "$name")"
    mkdir -p "$CCH_E2E_STACK_DIR/results"
    export CCH_E2E_OBSERVE_FILE="${CCH_E2E_OBSERVE_FILE:-$CCH_E2E_STACK_DIR/results/observations-$(date +%Y%m%dT%H%M%S).jsonl}"
    echo "observations -> $CCH_E2E_OBSERVE_FILE"
    (cd "$HERE" && GOTMPDIR="$E2E_HOME/gotmp" go test -count=1 -timeout 60m ./e2e/ "$@")
    ;;
  load)
    [[ $# -ge 1 ]] || die "usage: load <name> [loadgen args]"
    name="$1"; shift
    build_bins
    run_loadgen "$name" loadgen "$@"
    ;;
  upgrade)
    # Upgrade continuity on one stack: seed on <from>, swap the app image to
    # <to> with the same data and compose file, verify, optionally roll back.
    [[ $# -ge 5 ]] || die "usage: upgrade <name> <from-image> <to-image> <app_port> <mock_control_port> [--rollback]"
    name="$1"; from="$2"; to="$3"
    "$0" up "$name" "$from" "$4" "$5"
    CCH_E2E_UPGRADE_PHASE=pre "$0" e2e "$name" -run TestUpgradeContinuity -v
    "$0" swap "$name" "$to"
    CCH_E2E_UPGRADE_PHASE=post "$0" e2e "$name" -run TestUpgradeContinuity -v
    if [[ "${6:-}" == "--rollback" ]]; then
      "$0" swap "$name" "$from"
      CCH_E2E_UPGRADE_PHASE=rollback "$0" e2e "$name" -run TestUpgradeContinuity -v
    fi
    ;;
  bench)
    # One measured load scenario on a fresh app container under the fixed
    # resource envelope (stack/override.load.yaml). Result JSON combines the
    # loadgen summary with cgroup memory/CPU of the app container.
    [[ $# -ge 2 ]] || die "usage: bench <name> <scenario> [loadgen run args]"
    name="$1"; scenario="$2"; shift 2
    [[ "$scenario" =~ ^[a-zA-Z0-9._-]+$ ]] || die "invalid scenario name: $scenario"
    dir="$(stack_dir "$name")"
    build_bins
    set_stack_var "$dir/stack.env" CCH_E2E_LOAD_LIMITS 1
    set_stack_var "$dir/stack.env" CCH_E2E_MOCK_RECORD false
    compose "$name" up -d --wait --wait-timeout 300
    world="$dir/results/load-world.json"
    # Replace previous root-owned or shared seed files, too.
    if [[ ! -O "$world" || "$(stat -c %a "$world")" != 600 ]]; then
      token="$(grep '^ADMIN_TOKEN=' "$dir/.env" | cut -d= -f2-)"
      CCH_E2E_ADMIN_TOKEN="$token" run_loadgen "$name" -e CCH_E2E_ADMIN_TOKEN loadgen seed
    fi
    compose "$name" up -d --force-recreate --wait --wait-timeout 300 app
    "$BIN_DIR/cgsample" -container "cch-re-$name-app-1" -check
    run_loadgen "$name" loadgen run -name warmup -c 16 -d 20s >/dev/null
    ts="$(date +%Y%m%dT%H%M%S)"
    prefix="$dir/results/bench-$scenario-$ts"
    "$BIN_DIR/cgsample" -container "cch-re-$name-app-1" -interval 1s \
      -out "$prefix-cgroup.jsonl" -summary "$prefix-cgroup.json" >/dev/null &
    sampler=$!
    load_status=0
    run_loadgen "$name" loadgen run -name "$scenario" "$@" >"$prefix-load.json" || load_status=$?
    sleep 2
    kill -INT "$sampler"; wait "$sampler"
    (( load_status == 0 )) || exit "$load_status"
    # Accounting completeness: every request the client saw succeed must have a
    # finished request row with tokens and a non-zero cost. Rows are flushed
    # asynchronously. Keep the last sample even when the deadline expires.
    expected="$(jq -er .summary.ok "$prefix-load.json")"
    agent="$(jq -er .userAgent "$prefix-load.json")"
    key_id="$(jq -er .keyId "$prefix-load.json")"
    db_user="$(grep '^DB_USER=' "$dir/.env" | cut -d= -f2-)"
    db_name="$(grep '^DB_NAME=' "$dir/.env" | cut -d= -f2-)"
    accounting_ok=false
    deadline=$((SECONDS + 60))
    while true; do
      compose "$name" exec -T postgres psql -U "$db_user" -d "$db_name" -XAt \
        -v ON_ERROR_STOP=1 -v key_id="$key_id" -v agent="$agent" >"$prefix-accounting.json" <<'SQL'
      select json_build_object(
        'rows', count(*),
        'unfinished', count(*) filter (where status_code is null),
        'ok', count(*) filter (where status_code = 200),
        'okWithoutTokens', count(*) filter (where status_code = 200 and coalesce(input_tokens, 0) = 0),
        'okWithoutCost', count(*) filter (where status_code = 200 and coalesce(cost_usd, 0) = 0))
      from message_request
      where key = (select key from keys where id = :'key_id'::int) and user_agent = :'agent';
SQL
      if jq -e --argjson expected "$expected" '
          .ok == $expected and .unfinished == 0 and .okWithoutTokens == 0 and .okWithoutCost == 0
        ' "$prefix-accounting.json" >/dev/null; then
        accounting_ok=true
        break
      fi
      (( SECONDS < deadline )) || break
      sleep 2
    done
    # loadgen prints logs to stderr and the result JSON to stdout.
    jq -n --arg image "$(grep '^CCH_E2E_IMAGE=' "$dir/stack.env" | cut -d= -f2-)" \
      --slurpfile load "$prefix-load.json" --slurpfile cg "$prefix-cgroup.json" \
      --slurpfile acct "$prefix-accounting.json" \
      '{image: $image, scenario: $load[0].name, load: $load[0].summary, app: $cg[0], accounting: $acct[0]}' >"$prefix.json"
    echo "bench result -> $prefix.json"
    jq -c '{image, scenario, ok: .load.ok, errors: .load.errors, rps: .load.rps, ttfbP99: .load.ttfbMs.p99, overheadP99: .load.overheadTotalMs.p99, peakMiB: .app.peakMemoryMiB, rssByComm: .app.peakRssMiBByComm, cpu: .app.avgCpuCores, oom: .app.oomKillEvents, accounting}' "$prefix.json"
    if [[ "$accounting_ok" != true ]]; then
      die "accounting mismatch for $expected successful requests (see $prefix.json)"
    fi
    ;;
  ps)
    compose "$1" ps
    ;;
  logs)
    name="$1"; shift
    compose "$name" logs --no-color --tail=500 "$@"
    ;;
  down)
    [[ $# -ge 1 ]] || die "usage: down <name> [--purge]"
    name="$1"
    compose "$name" --profile load down --remove-orphans
    if [[ "${2:-}" == "--purge" ]]; then
      dir="$(stack_dir "$name")"
      # Database files are owned by container users; delete them from a container.
      docker run --rm -v "$dir:/stack" alpine:3.21 rm -rf /stack/data
      rm -rf "$dir"
    fi
    ;;
  *)
    sed -n '2,20p' "$0"
    exit 1
    ;;
esac
