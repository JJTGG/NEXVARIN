# NEXVARIN Console development workflows

**Development only.** The Console is a separate, small Go module with its React/TypeScript UI built into the server binary. It operates on the real Engine REST API; no separate operational database. Authenticated build/deploy submission is enabled against the configured test repository; the Engine performs the work. No other operation type is enabled. No cancellation, cleanup, manual reconciliation, preview link or live workload health capability is claimed.

The approved architecture requires a trusted host connector/profile and restricted HTTPS ingress before production deployment. None are implemented here. The development Console refuses to start unless explicitly enabled for trusted local development and both listener and Engine target are literal IPv4 loopback addresses. **Do not expose, proxy or deploy this binary into a workload container.** It uses a host-held Engine token only as the approved local-development adapter.

## Prerequisites

Go 1.27.5 (module baseline 1.27), Node 24/npm, a trusted development host, an existing Engine API with its own database and authorized configured repository. Build from the repository root:

```sh
cd console/web
npm ci
npm run lint
npm run build
cd ../server
go test -race ./...
go vet ./...
mkdir -p ../bin
go build -o ../bin/nexvarin-console .
```

The Vite build generates embedded assets in `server/assets`; they are ignored in Git. Run the frontend build before the Go commands. Go source and npm/Go dependency locks are checked in.

## Local operator setup

Use a dedicated test Engine and test token. Set the Console's own operator password (minimum 12 bytes), separate from the Engine token. These commands use Bash, run from the repository root:

```bash
umask 077
mkdir -p "$HOME/.config/nexvarin/console-dev"
read -rsp "Console operator password: " CONSOLE_PASSWORD; printf '\n'
printf '%s\n' "$CONSOLE_PASSWORD" | console/bin/nexvarin-console hash-password > "$HOME/.config/nexvarin/console-dev/password.hash"
unset CONSOLE_PASSWORD
read -rsp "Existing test Engine API token: " ENGINE_TOKEN; printf '\n'
printf '%s\n' "$ENGINE_TOKEN" > "$HOME/.config/nexvarin/console-dev/engine.token"
unset ENGINE_TOKEN
chmod 600 "$HOME/.config/nexvarin/console-dev/"{password.hash,engine.token}

export NEXVARIN_CONSOLE_DEV=1
export NEXVARIN_CONSOLE_LISTEN_ADDR=127.0.0.1:4173
export NEXVARIN_CONSOLE_ENGINE_ADDR=127.0.0.1:8080
export NEXVARIN_CONSOLE_ENGINE_TOKEN_FILE="$HOME/.config/nexvarin/console-dev/engine.token"
export NEXVARIN_CONSOLE_PASSWORD_HASH_FILE="$HOME/.config/nexvarin/console-dev/password.hash"
# Replace these two values with actual authorized test IDs.
export NEXVARIN_CONSOLE_PROJECT_ID='YOUR-PROJECT-UUID'
export NEXVARIN_CONSOLE_REPOSITORY_ID='YOUR-REPOSITORY-UUID'
export NEXVARIN_CONSOLE_PROJECT_LABEL='Development'
export NEXVARIN_CONSOLE_REPOSITORY_LABEL='Test repository'
console/bin/nexvarin-console
```

Open `http://127.0.0.1:4173` on the same trusted development host. Literal IPv4 loopback only; use that address, not localhost or a public alias. HTTP is for development only. Session cookie is HttpOnly, host-only (cookies are not port-isolated), SameSite=Strict; production Secure/TLS cookies and independent ingress remain required. Use a dedicated browser profile for development and do not trust other local services. Restart to rotate the hash/token and invalidate all in-memory sessions. Five sessions maximum, 30-minute request inactivity, eight-hour absolute expiration; the development auth limiter throttles all attempts to five per ten minutes and one concurrent hash verification (production rate policy requires measurement). No default credentials, proxy forwarding, direct Engine DB access or browser bearer token.

## Acceptance

```sh
cd console/web
npx playwright install chromium
npm run test:e2e
```

The browser suite launches the compiled Console and a deterministic test-only HTTP fixture on loopback. The fixture is **not** the Engine. The CI also builds the actual Engine API, applies all migrations to disposable PostgreSQL, seeds read-model fixtures and executes the same browser suite against that process. Seed rows are not proof of real builds or runtime execution. A separate opt-in Engine integration harness routes the real build/deploy test submissions through the authenticated Console before independently verifying Engine execution. A local fixture run can instead use a compatible installed Chromium via `PLAYWRIGHT_CHROMIUM_EXECUTABLE=/path/to/chromium`.

Read paths: connection observations, configured scope, operation listing/detail, filtered loaded build/deploy histories and verified artifact listing. Unknown state stays unknown. Engine operation errors and local image references are omitted instead of forwarding unreviewed upstream text. Filtering is limited to loaded pages and counts are marked accordingly. Active operation detail polls with bounded backoff while visible, and stops for terminal or unknown statuses. New build/deploy confirmation persists one nonsecret intent receipt in tab sessionStorage; recovery resends the same request and key. Closing the tab/browser may lose the receipt. Inspect operations before explicitly abandoning or creating a new intent. The verified-artifact eligibility check searches at most 500 records; exact lookup and deployment route read models remain future Engine work. See the [approved architecture](../docs/console/architecture-and-delivery-plan.md) and [P1 specification](../docs/console/p1-interface-security-specification.md).
