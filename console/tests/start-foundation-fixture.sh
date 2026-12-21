#!/usr/bin/env bash
set -euo pipefail
base="$(cd "$(dirname "$0")/.." && pwd)"
tmp="$(mktemp -d)"
engine_pid=""
console_pid=""
cleanup() {
  if [[ -n "$console_pid" ]]; then kill "$console_pid" 2>/dev/null || true; wait "$console_pid" 2>/dev/null || true; fi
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
"$base/bin/nexvarin-console" & console_pid=$!
wait "$console_pid"
