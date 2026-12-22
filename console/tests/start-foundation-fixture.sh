#!/usr/bin/env bash
set -euo pipefail
base="$(cd "$(dirname "$0")/.." && pwd)"
tmp="$(mktemp -d)"
engine_pid=""
console_pid=""
connector_pid=""
cleanup() {
  if [[ -n "$console_pid" ]]; then kill "$console_pid" 2>/dev/null || true; wait "$console_pid" 2>/dev/null || true; fi
  if [[ -n "$connector_pid" ]]; then kill "$connector_pid" 2>/dev/null || true; wait "$connector_pid" 2>/dev/null || true; fi
  if [[ -n "$engine_pid" ]]; then kill "$engine_pid" 2>/dev/null || true; wait "$engine_pid" 2>/dev/null || true; fi
  rm -rf -- "$tmp"
}
trap cleanup EXIT
trap 'exit 130' INT TERM
umask 077
export NEXVARIN_API_TOKEN="fixture-only-0123456789abcdef01234567"
export NEXVARIN_API_SUBJECT="console-fixture"
export NEXVARIN_LISTEN_ADDR="127.0.0.1:4181"
export NEXVARIN_PROCESS=api
export NEXVARIN_CONSOLE_DEV=1
export NEXVARIN_CONSOLE_LISTEN_ADDR="127.0.0.1:4173"
export NEXVARIN_CONSOLE_ENGINE_ADDR="$NEXVARIN_LISTEN_ADDR"
export NEXVARIN_CONSOLE_PROJECT_ID="10000000-0000-4000-8000-000000000001"
export NEXVARIN_CONSOLE_REPOSITORY_ID="20000000-0000-4000-8000-000000000001"
export NEXVARIN_CONSOLE_PROJECT_LABEL="Acceptance project"
export NEXVARIN_CONSOLE_REPOSITORY_LABEL="Acceptance repository"
export NEXVARIN_CONSOLE_ENGINE_TOKEN_FILE="$tmp/token"
export NEXVARIN_CONSOLE_PASSWORD_HASH_FILE="$tmp/hash"
printf '%s\n' "$NEXVARIN_API_TOKEN" > "$tmp/token"
printf '%s\n' "fixture-only-password" | "$base/bin/nexvarin-console" hash-password > "$tmp/hash"
if [[ "${CONSOLE_TEST_REAL_ENGINE:-}" == "1" ]]; then
  : "${CONSOLE_TEST_ENGINE_BINARY:?Set compiled Engine binary}"
  : "${DATABASE_URL:?Set test database URL}"
  "$CONSOLE_TEST_ENGINE_BINARY" & engine_pid=$!
else
  node "$base/tests/engine-fixture.mjs" & engine_pid=$!
fi
for i in $(seq 1 50); do
  if curl -fsS "http://127.0.0.1:4181/health/live" >/dev/null 2>&1; then break; fi
  kill -0 "$engine_pid"
  sleep .1
done
curl -fsS "http://127.0.0.1:4181/health/live" >/dev/null
if [[ "${CONSOLE_TEST_CONNECTOR:-}" == "1" ]]; then
  mkdir -m 700 "$tmp/socket"
  socket="$tmp/socket/control.sock"
  NEXVARIN_CONNECTOR_PROTOTYPE=1 \
  NEXVARIN_CONNECTOR_SOCKET="$socket" \
  NEXVARIN_CONNECTOR_ENGINE_ADDR="$NEXVARIN_LISTEN_ADDR" \
  NEXVARIN_CONNECTOR_ENGINE_TOKEN_FILE="$tmp/token" \
  NEXVARIN_CONNECTOR_PROJECT_ID="$NEXVARIN_CONSOLE_PROJECT_ID" \
  NEXVARIN_CONNECTOR_REPOSITORY_ID="$NEXVARIN_CONSOLE_REPOSITORY_ID" \
  NEXVARIN_CONNECTOR_EXPIRES_AT="$(date -u -d '+30 minutes' +%Y-%m-%dT%H:%M:%SZ)" \
    "$base/bin/nexvarin-console" host-connector & connector_pid=$!
  for i in $(seq 1 50); do
    if curl -fsS --noproxy "*" --unix-socket "$socket" http://nexvarin-connector.invalid/health/live >/dev/null 2>&1; then break; fi
    kill -0 "$connector_pid"
    sleep .1
  done
  curl -fsS --noproxy "*" --unix-socket "$socket" http://nexvarin-connector.invalid/health/live >/dev/null
  # The Console process receives neither the token nor a token file reference,
  # nor direct Engine address. Engine + connector are independent host processes.
  env -u NEXVARIN_API_TOKEN -u NEXVARIN_CONSOLE_ENGINE_TOKEN_FILE -u NEXVARIN_CONSOLE_ENGINE_ADDR \
    NEXVARIN_CONSOLE_CONNECTOR_SOCKET="$socket" "$base/bin/nexvarin-console" & console_pid=$!
else
  "$base/bin/nexvarin-console" & console_pid=$!
fi
wait "$console_pid"
