# P4b.1 — host connector prototype

P4a baseline: 240b178e72a2a76af5db5041c905334676cc6584. Both Engine and Console validation succeeded.

## Boundary and configuration

A separate host process runs the same binary with the explicit `host-connector` subcommand, only with `NEXVARIN_CONNECTOR_PROTOTYPE=1`. It listens **only** on a private Unix-domain socket. There is no host TCP listener for the connector, generic proxy, URL override, arbitrary headers, redirects, tunnel or shell command. The host process holds the Engine token. Console development BFF optionally connects to this socket with no Engine token or direct Engine address. Both independently validate the exact configured project/repository, typed request and scoped response. Only health, read endpoints and build/deploy submissions are permitted, with the existing idempotency semantics.

Host connector configuration:
- `NEXVARIN_CONNECTOR_SOCKET`: canonical absolute path in an operator-provisioned 0700 directory owned by the host service account; socket 0600. Existing paths are refused.
- `NEXVARIN_CONNECTOR_ENGINE_ADDR`: literal IPv4 loopback and port.
- `NEXVARIN_CONNECTOR_ENGINE_TOKEN_FILE`: regular private file, separate from any operator password.
- `NEXVARIN_CONNECTOR_PROJECT_ID`, `NEXVARIN_CONNECTOR_REPOSITORY_ID`: exact canonical UUIDs.
- `NEXVARIN_CONNECTOR_EXPIRES_AT`: UTC RFC3339 future time, at most 24 hours ahead. Stop/expiry cancels active requests and closes the listener. The Engine may already have committed a mutation; recover via the same idempotency key.

BFF: keep existing explicit loopback dev/session configuration; set `NEXVARIN_CONSOLE_CONNECTOR_SOCKET` to the single socket. Do not set any direct Engine address, token file, connector token file or Engine token environment variable on the BFF. No fallback on failure.

This is a host-only prototype, not a secure launch grant. Same service UID and host administrators are trusted, not distinct tenants. Restarting with valid config after signal shutdown remains possible. Do not mount this socket into ordinary workloads, expose the Console publicly, or use this as production authentication. The browser still uses development-only loopback HTTP.

## Validation

Local protocol tests on loopback test-only transport exercise exact routes, cross-scope denial, malformed requests, header redaction, identical idempotency replay and cancellation. The executor denies AF_UNIX creation; real Unix socket test is skipped only with explicit local `NEXVARIN_TEST_SKIP_UNIX_SOCKET=1`. GitHub Actions does not set that flag. Mandatory CI includes real socket round-trip plus separate-process browser fixture and real Engine API/PostgreSQL submissions routed through the connector without the BFF holding the bearer token.

## Next: deployment-bound grant and protected ingress

Before mounting any socket, implement a durable host-only reservation, bind it to one exact operation and immutable artifact digest, then transactionally claim it under the owning deployment/worker lease. Revocation must persist on restart. Reconcile uncertain launches against the grant and runtime without accidentally downgrading to generic preview routing. Socket directory ownership, rootless namespace mapping, read-only mount behavior and isolation from ordinary/same-image other deployments must be proven on actual Podman. A separately controlled private TLS ingress must be established and verified before any privileged Console launch; generic route reconciliation must never expose it. No launch-profile, Engine mutation or ingress changes are included in this prototype.
