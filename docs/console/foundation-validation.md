# Console foundation delivery record

Baseline: approved P1 at `621bd725038df00d68dfd413c533ca77a97a5282` (Engine baseline `7dac0221c664d396b5a24c58a34ca8f114f64efd`). Dedicated `console/foundation` branch; no changes to Engine source.

## Implemented

- Separate Go module with React/TypeScript/Vite bundle embedded in a single binary.
- Explicit trusted-host development mode, loopback-only binding, host-held Engine credential file, separately provisioned Argon2id operator credential, bounded in-memory sessions/login attempts, same-origin and CSRF checks, no browser bearer token, protected read-only API.
- Typed Engine health, operation and artifact client; scope/response validation, cursor bounds, redacted output and independently reported dependency observations. Internal typed build/deploy submission adapter tested but not exposed.
- Responsive read-only overview, configured repository, operations and detail, build/deployment operation histories, verified artifacts and session view. No fake resource counts, progress, preview or workload status.
- Locked npm/Go dependencies and dedicated Console CI workflow.

## Local validation (2026-12-21)

Using Go 1.27.5, Node 24.24.0 and Chrome for Testing headless shell 161.0.8219.4:

- TypeScript check, ESLint, Vite UI build; Go tests with race detector, vet and compiled embedded binary.
- Browser suite: 2 passed against deterministic test-only HTTP fixture (desktop, mobile, login/logout, pagination, operation uncertainty and artifact links).
- Browser suite: 2 passed against the compiled real Engine API with PostgreSQL 17.12, all six existing migrations applied to a disposable test database and explicit read-contract fixture rows. The rows are not proof of real execution or OCI integrity. No production data or credentials used.
- Actual Engine with no database configured: liveness reported available, readiness unavailable; read operation returned safe unavailable error rather than fictitious empty list.

## Remaining gates and deliberate restrictions

This is not the production Console. The host connector, trusted launch grant, protected ingress/TLS and deployment/route read model are not implemented or validated. The development binary refuses nonloopback mode. No UI mutation is registered (including build/deploy), and no Engine database state is persisted by the Console. Operation detail uses generic failure presentation with unreviewed upstream error text omitted; exact artifact and deployment read endpoints, active-operation polling, safe failure mappings, build/deploy confirmation and receipt recovery are later work. Cookie Secure/TLS enforcement and production source-aware login rate policy require the production transport ADR. The foundation's manual refresh and fixture read histories are not operational launch acceptance.

See [P1](p1-interface-security-specification.md) and [local runbook](../../console/README.md). CI provides repeatable verification and does not substitute for persistent-host operational acceptance. No merge or deployment is implied.
