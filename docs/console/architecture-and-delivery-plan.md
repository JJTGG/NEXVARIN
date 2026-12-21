# NEXVARIN Console — Architecture and Delivery Plan

**Revision:** 0.1 — approved architecture baseline  
**Status:** Approved by JAYJAYTGG on 2026-12-21; architecture/planning only. Implementation and production acceptance remain separate gates.  
**Date:** 2026-12-21  
**Engine baseline:** `7dac0221c664d396b5a24c58a34ca8f114f64efd` (Engine PR #1; not merged)  
**Related:** [Engine integration notes](engine-handoff.md), [OpenAPI](../../api/openapi.yaml)

## 1. Purpose and boundaries

The Console is NEXVARIN's browser-based operator interface. It presents the Engine's actual control-plane state and submits authorized operations through its existing API. The Engine remains the source of truth for orchestration, persistence, build execution, runtime execution, ingress and reconciliation. The Console is not a second deployment platform.

Release 1 is a self-hosted, single-operator, single-Engine installation, initially using one explicitly configured project and repository (with an extensible allowlist). The planned delivery milestone is January 15, 2027, conditional on the Engine and host acceptance gates. It is a target, not evidence of readiness.

Hard constraints:

- Deploy and run the production Console on the NEXVARIN Engine itself; no Vercel or required external hosted service.
- Do not add a parallel business backend, shadow operation database, worker, deployment scheduler or direct database access.
- Serve the Console and its browser-facing API on the same origin. Engine credentials stay on the trusted host; never in a browser, build context, client bundle, image layer or browser log.
- Reflect persisted Engine state, including uncertain outcomes. Do not fabricate progress, previews, logs, runtime health or operations.
- Preserve operator access and recovery even when the Console is unavailable. The Engine can operate and be recovered independently.
- Keep arbitrary user workloads isolated from privileged control-plane access.

Multiple users, teams/RBAC, SSO, billing, multi-host orchestration, public registration, repository-provider integrations, interactive terminals, real-time log streaming, domain management, runtime metrics and automated Console self-updates are not in the first release. Their omission is deliberate, not a UI placeholder.

## 2. Proposed architecture

```mermaid
flowchart TD
    U["Operator browser"] --> H["Private HTTPS ingress"]
    H --> C["Console container: UI + BFF"]
    C --> B["Host control connector"]
    B --> E["Engine control API"]
    E --> X["Engine workers and state"]
```

The Console is a separate buildable module in the same repository, not a replacement for the Engine's existing Go executable.

| Layer | Proposed choice | Responsibility |
|---|---|---|
| UI | React, TypeScript, Vite | Responsive routes, forms, state presentation and bounded polling |
| Browser-facing server (BFF) | Go HTTP server, typed client, embedded compiled UI | Same-origin assets, operator session, scope and input enforcement, safe API translation |
| Host connector | Small, typed Go service on a local Unix socket (design/implementation required) | Custody of Engine bearer token and least-scope forwarding |
| Engine | Existing Go API and control plane | Authoritative operations, verified OCI artifacts, execution and reconciliation |
| Distribution | Single Console OCI image; separate trusted host bootstrap/config | Build and deploy the Console using the Engine |

The Go BFF is an integration and security boundary, not an independent source of operational data. No Console business database is needed initially. Use pinned dependencies and reproducible builds. React/TypeScript/Vite and an embedded Go server are proposed choices for review; no implementation has been selected or committed yet.

Suggested repository structure (illustrative):

```text
console/
  web/                 UI and client types
  server/              Go HTTP server/BFF, session, typed Engine adapter
  tests/               UI/browser/integration acceptance
  Dockerfile           Compile UI and server; minimal runtime image
docs/console/          Decisions, contracts and operating runbooks
```

A host connector belongs in a narrowly scoped host-side Engine integration package, not inside the unprivileged Console image. The exact package layout and module boundary should follow the approved ADR.

## 3. API and release-one screens

The Engine baseline actually registers the following routes. OpenAPI descriptions of planned capabilities are not enough to make them available.

| Engine route | Console usage |
|---|---|
| GET /health/live | Engine process liveness |
| GET /health/ready | Engine database readiness; not comprehensive workload readiness |
| GET /v1/projects/{projectId}/repositories/{repositoryId}/operations | Cursor-paginated activity and build/deploy history |
| GET /v1/operations/{operationId} | Exact operation details |
| GET /v1/projects/{projectId}/repositories/{repositoryId}/artifacts | Cursor-paginated verified OCI artifacts |
| POST /v1/projects/{projectId}/repositories/{repositoryId}/operations | Build and deploy requests |

All control requests use the configured owner-authorized scope; the BFF and connector check scope and operation identity independently. The operation response includes project and repository IDs, so lookups must verify both before returning data. Lists also undergo scope validation. A browser-supplied ID is never authority. Preserve opaque cursors, fetch bounded pages, and do not infer total counts from one page.

| Screen | Functional release-one behavior |
|---|---|
| Overview | Engine liveness/readiness, selected configured repository, recent operations; distinguish current state from stale results |
| Repositories | Operator-configured repository identity and selection; no discovery or registration until Engine support exists |
| Operations | Canonical activity, status, attempts, dates, source revision and sanitized failure summary; operation detail is linkable |
| Builds | Build-operation view and immutable commit submission; link each successful build to verified artifacts as available |
| Artifacts | Verified OCI digest, build operation, commit revision, verification time; offer deploy only for a succeeded build and matching visible verified artifact |
| Deployments | Deployment-operation history and detail; actual deployment/route status requires the read model in section 7 |
| Session | Logout and connection/scope information; not an infrastructure settings editor |

The Builds and Deployments views may initially filter the loaded operation pages; their labels must make the page/filter scope clear and support loading more. Dedicated server-side filters can be added to the Engine later. No fabricated global statistics or totals.

Design approach: original, restrained infrastructure interface, accessible keyboard navigation, status communicated by text as well as color, responsive layouts, clear loading/empty/error states. Do not design or implement visual polish ahead of architecture approval. Design for WCAG 2.2 AA as a target, to be tested rather than claimed.

## 4. Operator workflows and failure semantics

### Build

1. Select an allowed configured repository.
2. Enter a full lowercase immutable Git commit hash (40 or 64 hexadecimal characters).
3. Validate and submit `operationType: build` with `sourceRevision` via the Engine collection.
4. Record the returned operation ID and render persisted state.
5. A succeeded build is not a deployable artifact by itself: fetch the artifact list, match `buildOperationId`, repository, revision and verified digest.

### Deploy

1. Select a verified OCI artifact associated with a succeeded build in the selected repository.
2. Enter an integer application port from 1 to 65535 and review repository, artifact digest, commit and port.
3. Require explicit deploy confirmation; submit `operationType: deploy` with `artifactId` and `applicationPort`.
4. Track the deployment operation independently from its build.
5. Do not equate a successful deployment operation with a currently healthy workload, live route or working preview. Display these only from the authoritative deployment/route read model when available.

### Idempotency

For a new confirmed intent, generate one high-entropy Idempotency-Key. Preserve the key and exact canonical non-secret request fields until the response is known. A bounded same-tab sessionStorage receipt can survive reload; never store credentials or session tokens there, clear resolved or abandoned receipts, and do not use it as operation state. If a response is lost or the connection fails, explicitly offer recovery using the same key and identical payload. Do not create a new key automatically or silently resubmit a changed intent. HTTP 202 means accepted; HTTP 200 with the documented replay header returns the existing operation; a conflict is shown rather than bypassed. A lost receipt (e.g. closed browser) requires inspection of Engine history before any new intent. No claim of cross-device receipt durability.

### Operation truth table

| Engine status | Display / behavior |
|---|---|
| queued | Queued |
| running | Running; no estimated percentage |
| retry_wait | Scheduled retry / waiting; do not submit another operation |
| cancel_requested | Cancellation requested; outcome pending |
| needs_reconciliation | Outcome uncertain; Engine must reconcile; no blind retry, no unsupported manual reconcile button |
| succeeded | Operation completed; resource health is a separate question |
| failed | Failed; show only safe failure information |
| cancelled | Cancelled |

The last three statuses are terminal. Poll active operations conservatively (proposal: 2–5 seconds while visible, with backoff up to 30 seconds on transport errors); stop terminal detail polling, suspend inactive/hidden views, bound concurrency, and cancel outstanding requests on navigation. For reconciliation, show last recorded state until the Engine makes a definitive transition. API/transport failure is not an operation failure. Preserve last successful results with an explicit stale indicator and last fetch time rather than synthesizing state. Unknown future statuses are displayed safely and conservatively, with no action inferred.

## 5. Security model

- Initial identity: one provisioned operator; no public signup or sharing. The Engine bootstrap token is never the operator's browser login secret. Require a separately configured operator credential (salted strong password hash, secure operator provisioning, rate limits and login failure handling); the precise authentication choice is subject to security ADR review. Private network/access restriction and HTTPS are required for deployed use.
- Use unpredictable server-side sessions with expiry, rotation on authentication, revocation on logout and secure, HttpOnly, SameSite cookies; enforce CSRF and expected-origin validation for state-changing requests. Restart may invalidate sessions and require reauthentication. Local development has a narrowly scoped loopback-only exception, not a production TLS bypass.
- Validate every request against explicit endpoint, method, allowed operation type, scope and data schemas. Bound request bodies, response sizes, pagination, timeouts and concurrency. No arbitrary URL/path proxy, shell execution, runtime socket, Engine database, Caddy administration or privileged filesystem access from the browser/BFF.
- Sanitize errors and structured logs; redact credentials, cookies and secrets. Escape displayed data, use CSP and frame restrictions, and prevent caching of private responses. Record safe request correlation and action identifiers; do not claim user auditing beyond available evidence.
- Separate the host's Engine token, host connector config and Console session credential. Operator-controlled external runtime provisioning and rotation are required; none go into source, build args, image or UI payload. No hidden external telemetry.
- A compromised Console can attempt the allowed operator actions: least-scope enforcement at the host connector, rate limits, explicit deploy confirmations, revision/artifact validation, secrets isolation and host-side audit/correlation reduce impact but do not make it harmless.

## 6. Critical self-hosting dependency: trusted control-plane access

At the reviewed Engine baseline the API listens on host loopback; the Podman runtime publishes the workload on a dynamic loopback port and runs it in an isolated network. A Console container's localhost is not the host's localhost. There is no existing generic deployment capability to safely mount a control socket or inject runtime credentials/config. The preview route of a normal workload is not a secure administrative ingress design.

**Proposed ADR direction:** provision a narrowly scoped host connector that owns the Engine token on the host and forwards typed requests to the loopback API. Only a specifically authorized Console workload can reach its Unix socket.

Requirements for this direction:

1. A host-admin-provisioned, deny-by-default deployment profile binds only the dedicated connector socket and narrowly scoped runtime config/session credential to a specifically approved Console repository, artifact digest and deployment identity. No arbitrary user-requested mounts, host networking, Engine bearer-token mount, root filesystem mount or access to Podman/Caddy administration. Resolve and pin the exact verified immutable image; fail closed when the identity does not match.
2. The socket lives in a restricted host path with controlled permissions. Validate isolation under the actual rootless Podman UID mapping/network arrangement; filesystem permission alone is not treated as proof of caller identity. Unrelated workloads, including other artifacts from the Console repository, must not be able to connect or gain this profile.
3. The connector allowlists the minimum typed Engine methods, fixed target address, owner/project/repository scopes and build/deploy actions; validates returned operation scope and artifact provenance; imposes limits and sanitization. No general-purpose HTTP tunneling.
4. Explicit operator-controlled rotation/revocation of the connector and profile. Ordinary Console deploy actions cannot authorize new privileged artifact digests, extend their scopes, or create privileged mount profiles. Console upgrades require separate host approval and protected recovery steps.
5. Provide an operator-only HTTPS ingress/listener or equivalent private access path with TLS and an independent operator session; do not publish unrestricted generic previews for this administrative workload. Verify ingress isolation and fail closed before any production exposure. Do not assume a domain or TLS certificate already exists.
6. A trusted operator can install/configure the connector, initially build and deploy the Console using the Engine API from the host, validate access and recover/rollback through the host even if the Console is broken. The Engine must not depend on the Console for execution.

Local development and test stages can run the BFF on the trusted host with a dedicated test configuration and the existing loopback Engine API. This does not qualify as a self-hosted production acceptance run.

This is an architectural proposal, not a validated Podman capability or completed change. A separate threat-model/ADR and hands-on prototype must establish confinement, runtime secret handling, protected ingress, connector revocation and recovery before selection is final. If the proposal cannot meet isolation requirements, reconsider the transport through a new ADR; do not expose the Engine API publicly as a shortcut.

## 7. Engine dependency register

| Dependency | Current baseline | Classification |
|---|---|---|
| Existing operations/artifact/readiness API | Implemented; use verified baseline | Development foundation |
| Deployment read model | Missing list/detail and route observation interface | Required for full Deployments screen and preview/status release claims |
| Trusted Console deployment profile, host connector, protected ingress and runtime credential provisioning | Missing | Blocks actual self-hosted release |
| Persistent host operational acceptance | CI passed at baseline; persistent reboot/restore/supervision/durability not yet demonstrated | Blocks production readiness |
| Repository/project discovery and registration APIs | Missing; configured IDs viable | Deferred unless scope changes |
| Cancellation | Planned, not accepted | No user action until implemented and verified |
| Cleanup/manual reconciliation | Not available as accepted operator workflows | No user action |
| Operation event history, logs and continuous runtime health monitoring | No accepted read endpoints in baseline | Deferred; no fake timeline/logs/health |

For deployment read-model design, propose owner-authorized repository deployment enumeration plus exact deployment detail, including deployment ID, originating operation/artifact identifiers, desired and observed lifecycle state, approved route hostname, desired and observed generation, observation timestamp and sanitized reason. Design exact schemas against the existing database and worker contracts before approval. Avoid returning private runtime addresses, lease tokens, filesystem paths or credentials. A route is clickable only when verified by an appropriate observed-state contract and a safe, authorized URL policy. Reconciliation remains an Engine responsibility. Sync OpenAPI, server route registration, contract tests and client types before shipping.

## 8. Delivery order and exit gates

| Phase | Output / exit gate |
|---|---|
| P0 Architecture approval | Scope, stack, trust boundary, read-model requirements and ADR work agreed |
| P1 Contract and infrastructure design | Exact truth table, typed request/response contract, protected ingress and connector ADR, threat test plan; Engine gap work tracked separately |
| P2 Foundation | Console build pipeline, responsive shell, server sessions, typed API integration, scope validation, test fixtures; run against real test Engine |
| P3 Core workflows | Overview, configured repo, Operations, Builds, Artifacts and deploy request/history; acceptance of idempotency, pagination and uncertainty UX |
| P4 Full deployment read model and trusted integration | Authoritative deployment/route display, hardened connector/profile/ingress implemented and independently tested |
| P5 Self-hosted release candidate | Engine builds the Console OCI image and deploys it; actual authenticated Console drives real builds and deployments; host-only bootstrap/rollback tested |
| P6 Operational acceptance | Engine and Console persistent host recovery tests, security tests, operating runbook, known limitations, release review and approval |

Planning target remains January 15, 2027. Proceed with P0–P3 where possible without waiting for full persistent-host acceptance, but never skip P4–P6 to hit the date. If the Engine baseline changes before merge, revalidate the Console contract against the accepted Engine revision.

## 9. Test and release contract

- CI: Go tests/build/vet, TypeScript typechecking, lint and UI build, browser tests and Engine contract tests. Use mocks for deterministic edge cases, not as proof of runtime integration.
- Security: unauthenticated and expired sessions, CSRF, foreign Origin, cross-project/repository IDs, tampered cursors and payload, revoked credential, forbidden methods/paths, arbitrary artifact privilege requests, unauthorized socket access, secret leakage checks, direct-port exposure and protected ingress checks.
- Functional: empty lists, cursor pagination, wrong scope, build success/failure, delayed verified artifact visibility, deploy post-confirmation, disconnected Engine, duplicate submission and uncertain response recovery with the same key, retry_wait, needs_reconciliation and stale display. Verify unavailable actions are absent.
- Real end-to-end: configured repository, real immutable commit, actual BuildKit build, verified OCI artifact, Podman runtime and Caddy routing; Engine operation and route read states agree with observed results. Deploy the Console with the Engine and verify an operator can use it to manage an ordinary workload.
- Operational: process/host restart under persistent storage, database backup and restore, worker supervision, crash/reconcile behavior, durable idempotency, private ingress recovery, connector credential rotation/revocation and rollback from a broken Console without relying on it. Run on the accepted Linux host; CI alone cannot satisfy these gates.
- Release approval: record commit/image digest, verified results, operator runbook, known limitations and outstanding risks. No production-ready declaration until required gates pass.

## 10. Decision record

The operator approved this architecture baseline, including the single-operator scope, React/TypeScript/Vite + Go BFF in a separate Console module, the host connector/profile ADR direction, the restricted operator ingress, the deployment read-model requirement and the release gates. The connector direction remains subject to threat-model, ADR and prototype validation; approval is not evidence of runtime safety. Visual design and the detailed screen specification follow architecture review. No Engine merge, production deployment, new user-facing service or application implementation is implied by this planning document.
