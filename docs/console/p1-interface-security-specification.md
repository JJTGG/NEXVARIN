# NEXVARIN Console — P1 interface, security and integration specification

**Revision:** 0.1 — proposed for review  
**Date:** 2026-12-21  
**Architecture:** [approved v0.1](architecture-and-delivery-plan.md)  
**Engine reference:** `7dac0221c664d396b5a24c58a34ca8f114f64efd`  
**Status:** Specification only. No new endpoints, connector, deployment profile, authentication service or UI are implemented by this document.

## 1. Invariants

1. The Console is an operator client of the existing Engine; no secondary persistence of Engine resource state, database access or worker from the Console.
2. The production Console itself is an Engine-deployed OCI workload, with a host-owned trust boundary. No public Engine API, external hosting or generic privileged workload profile.
3. Every repository action is independently authorized by the Console session, connector policy and Engine scope. Resource IDs, cursors, digest and operation key are identifiers, never authorization.
4. An operation result, recorded runtime observation, ingress convergence and actual application health are distinct facts.
5. No unresolved intent is retried using a fresh key without the operator creating a consciously separate intent. No inferred cancellation, cleanup, reconciliation action, or preview success.
6. The Console is recoverable from the trusted host without depending on itself.

## 2. Browser contract

Same-origin HTTPS; JSON under `/console/api/v1`. The server serves the embedded static application and the typed endpoints. Browser cannot specify an Engine URL or arbitrary proxy path. Exact route/method dispatch; unknown methods/routes rejected. All ID fields are canonical UUIDs, except scope display labels, revision hashes and opaque cursors. The client/server agree on the published schema. Initial server configuration contains one permitted project/repository plus safe display labels; it contains no repository enumeration claims. Additional allowlisted pairs are extensible, not a first-release requirement.

| Method and relative path | Result / purpose |
|---|---|
| GET /session | 200 {authenticated, expiresAt?, csrfToken?}; unauthenticated response omits private fields |
| POST /session | Operator login; 200 session metadata, secure cookie; 401 generic invalid login, 429 throttled |
| DELETE /session | Revoke current session; 204, expire cookie |
| GET /connection | Independent liveness and readiness observations, status and checkedAt; 200 even when dependency unavailable, not fabricated health |
| GET /repositories | Explicitly allowed configured scope labels and UUID pairs; no Engine discovery implied |
| GET /projects/{p}/repositories/{r}/operations | Existing Engine page (items, nextCursor); no total count |
| GET /projects/{p}/repositories/{r}/operations/{id} | Existing Engine operation mapped through scope-checked exact lookup |
| POST /projects/{p}/repositories/{r}/operations | Build/deploy only; preserve idempotency semantics below |
| GET /projects/{p}/repositories/{r}/artifacts | Existing verified-artifact page |
| GET /projects/{p}/repositories/{r}/artifacts/{id} | Proposed exact artifact lookup; unavailable until corresponding Engine contract accepted |
| GET /projects/{p}/repositories/{r}/deployments | Proposed deployment read page; unavailable until corresponding Engine contract accepted |
| GET /projects/{p}/repositories/{r}/deployments/{id} | Proposed deployment read detail; unavailable until corresponding Engine contract accepted |

Except login and session probe, require an authenticated session; mutation requests additionally require session-bound CSRF token and exact configured Origin, including logout. Login requires exact Origin and JSON content type; same-origin pre-login CSRF defense, no cross-origin CORS allowance. Session probe carries no credential beyond the cookie. Login request initially contains only a password for the provisioned single operator; no user enumeration.

Connection response proposed shape: `{liveness:{state,checkedAt},readiness:{state,checkedAt}}`, each state is ok/unavailable/unknown; unknown means no valid observation. A transport failure is unknown, not evidence the process is dead. No worker, Caddy or workload health indicators based solely on this API.

Engine list parameters: default limit 20, range 1–100, opaque cursor 1–1024 chars, no arbitrary filter or sorting forwarded. Reset cursor chain on scope/filter refresh; de-duplicate by ID across pages. Browser displays only loaded-page filtering for Builds and Deployments-history until server filter support is added. API request bodies bounded to 64 KiB or smaller per route, response bodies capped before decoding, typed output allowlist, bounded concurrency and timeouts. Do not return Engine transport errors, raw SQL/stack messages, headers, or upstream auth challenges.

### 2.1 Build and deploy intents

Build payload: `{"operationType":"build","sourceRevision":"<40 or 64 lowercase hex>"}`. Deploy payload: `{"operationType":"deploy","artifactId":"<uuid>","applicationPort":8080}` (example port, not a default). Port integer 1–65535. Reject unknown fields and duplicate JSON keys; require exactly one valid Idempotency-Key header, no use in URL/logs. Browser generates random high-entropy key once per confirmed submission, passes unchanged through BFF/connector to Engine. Do not add bespoke business operations beyond these.

Before offering a new deploy intent, require selected artifact's verified status, scope, source revision and associated succeeded build, checked against current Engine data. The worker remains responsible for authoritative artifact eligibility and runtime verification. Proposed exact artifact lookup avoids unbounded scans; until available, bounded verified-list lookup can support a development workflow with explicit unavailable result if not found within the bound. Replays of an uncertain previously submitted intent must reach Engine's idempotency decision with identical request/key/scope rather than being blocked solely by a mutable presentation preflight. Enforce authentication, scope, shape and operation-type policy on every replay; the Engine must enforce artifact scope independently on execution.

Successful response: Engine Operation schema, unchanged 202 new or 200 replay and validated Idempotency-Replayed header. Browser requires a valid operation ID and scope; malformed 2xx is treated as uncertain. No operation status inferred from a 202. Preserve a bounded nonsecret submission receipt before leaving the page (sessionStorage, no credential, scope+canonical fields+key+timestamp); only clear by confirmed acceptance or explicit operator abandonment. On session expiry reauthenticate before resuming the same intent. Closing browser may lose receipt; history inspection and explicit confirmation before creating another operation; no automatic new-key recovery.

| Outcome | Browser behavior |
|---|---|
| 202/new or 200/replay | Record authoritative operation ID; navigate to detail |
| 400/413/422 | Show validated safe input error; editing means new intent only when the prior attempt is conclusively rejected |
| 401 session expired | Reauthenticate and preserve unresolved receipt |
| 404 | Resource absent or out of allowed scope; do not distinguish |
| 409 | Explain conflict/inactive scope without exposing hidden records; do not bypass with automatic key change |
| 429 | Respect bounded Retry-After when valid; preserve key |
| 5xx, timeout, invalid/missing response | Acceptance unknown; manual same-key recovery |
| Engine auth failure | Connector/configuration unavailable (not browser login failure); do not leak token diagnostics |

Errors mapped into application/problem+json with safe code/title/status/requestId; browser uses explicit known code mappings, not raw upstream detail. Use no-store for private responses. Session/auth errors are separate from Engine readiness and operation state.

## 3. Engine read-model extension proposal

Current Engine registered routes are confirmed in `main.go`. The following endpoints are **new proposals**, not operational capabilities. Amend Engine OpenAPI with approved schemas and authorize in same owner/repository membership transaction pattern as existing endpoints.

- GET /v1/projects/{p}/repositories/{r}/artifacts/{id}: exact verified Artifact (same existing fields and verification filter).
- GET /v1/projects/{p}/repositories/{r}/deployments: cursor-paginated deployment history, ordered by immutable (created_at DESC, id DESC) tie-breaker; opaque scope-specific cursor, limit 1–100 default 20. Include past persistently recorded deployments with state clearly identified, not soft-deleted repositories or inaccessible scope.
- GET /v1/projects/{p}/repositories/{r}/deployments/{id}: same Deployment DTO, or 404 for absent/out-of-scope records.
- Optional exact query filter by `operationId` on deployments collection: scope-bound UUID matches existing last_operation_id. Required for a direct current deploy-operation-to-deployment link without scanning unbounded pages unless an equally bounded exact linkage contract is selected. Do not invent a deployment ID based on operation ID.

Schema source: migrations `000001_initial_control_plane.sql`, `000003_enforce_deployment_operation_uniqueness.sql`, `000006_add_deployment_routes.sql`, route reconciliation plan/store and deploy record helper. Preserve their state enumerations; do not promote observed states to real-time runtime health.

| Deployment field | Type / interpretation |
|---|---|
| id, projectId, repositoryId | UUID; scope checked |
| artifactId, lastOperationId | UUID or null; link only when accessible |
| environment | preview (current database contract) |
| desiredState | active / inactive / deleted |
| observedState | unknown / pending / deploying / ready / failed / stopping / stopped / deleting / deleted / needs_reconciliation |
| createdAt, updatedAt | RFC3339 UTC timestamp; updatedAt is row update, not health probe |
| deletedAt | nullable timestamp |
| route | null or RouteObservation below |

| RouteObservation field | Type / interpretation |
|---|---|
| id | UUID |
| hostname | canonical lowercase DNS hostname, not a full URL |
| desiredState | active / inactive |
| observedState | pending / active / removing / removed / needs_reconciliation |
| desiredGeneration, observedGeneration | positive decimal strings, observed nullable; match BIGINT exactly without JS rounding |
| lastReconciledAt | nullable timestamp; last recorded reconciliation observation, not live application uptime |
| lastErrorCode | nullable allowlisted sanitized code; no details |
| linkEligible | boolean computed server-side with current snapshot + explicitly configured HTTPS policy; false unless all prerequisites hold |

The Engine read transaction returns a coherent deployment+route snapshot, no external calls during reads. Do not expose runtime instance IDs, upstream/preview addresses, init secrets, lease owners, worker internals or private paths. Never infer a route from a hostname convention or from a successful operation.

`linkEligible` requires not deleted, deployment desired active and observed ready, validated upstream internally, route desired/observed active, matching desired/observed generation, recent valid reconciliation observation, no last error, and configured safe HTTPS hostname/access policy. Current route controller periodically rechecks converged active routes (5-minute due condition); propose a 7-minute maximum freshness for a link, to validate under real host scheduling. No existing policy implies HTTPS/DNS reachability; omit clickable link unless the operator configures and verifies access, and label as last verified route, not current application health. Client independently allowlists exact operator-approved hostname suffix/domain boundary and HTTPS; never navigates on raw URL fields. Expired observation, failed fetch, newer desired generation or any condition unknown disables link; show last known state separately. No active HTTP probing arbitrary hostname by Console.

Contract acceptance: exact scoped IDs including cross-project/repository negative tests, nulls/route absent, sorting/cursor and concurrent reads, very large generations, stale/uncertain route, deleted/inactive deployment, no private fields, correct direct operation link, OpenAPI tests and typed client schema parity. Implement on Engine change branch only when approved, not in the planning branch.

## 4. Host connector and trusted deployment ADR (proposed)

Considered:
- Public or broadly bound Engine API / browser bearer: rejected; violates credential and isolation invariants.
- Host-networked Console or generic bind mounts: rejected; expand privilege to arbitrary workload or bypass explicit scope.
- Host-resident BFF serving static Console only: useful for dev but fails full Engine self-hosting constraint.
- Narrow Unix-domain socket connector: selected as prototype direction, **not yet validated on rootless runtime**.

Control path: browser -> dedicated private HTTPS Caddy route -> Console BFF -> dedicated local Unix socket -> connector -> fixed host loopback Engine API. Connector uses compiled typed methods and an operator-owned policy, not a URL proxy. No redirect following, no dynamic host, no raw header pass-through. Independently validate request size/type, exact allowed scope, operation type and output DTO scope; send Engine token only to the fixed loopback destination. Control endpoint remains non-public; confirm host bind settings. Host and Engine processes are trusted; ordinary workload containers and all browser input are untrusted. Compromise of an approved Console grants only explicitly allowed operator actions, not infrastructure administration; that residual risk is meaningful.

### 4.1 Host-only launch grant

Proposed grant fields: policy version, allowed project/repository, verified immutable artifact ID and digest, exact deploy intent identity (bound to one operation and then its durable deployment record), expiry/revocation, socket identity and exact restricted ingress configuration reference. Host operator provisions grant through trusted local procedure, not browser or normal deployment API. Bind approval to the intended operation before privileged launch: a host-only preprovision sequence can reserve a single deployment idempotency key and exact artifact/request tuple, bind to persisted operation after acceptance, then to the record created under worker lease. The exact atomic claim mechanism is a P1 prototype exit condition, not decided implementation; fail closed on races, stale lease, uncertain identity, reuse, expiry or mismatch. An approved Console revision alone is insufficient to grant any new deployment. The worker must never accidentally start a privileged-intent workload as an ordinary publicly routed workload.

Use one restricted socket per authorized deployment identity, directory traversal/ownership checks, per-grant connector policy and revocable connection lifecycle. Mount only that socket and minimal read-only credential/config file needed for operator login (not Engine bearer token) into approved workload. If mounting individual socket inode, account for connector restart; choose tested rebind/redeploy mechanism or an equally narrow dedicated socket directory with no writable host content. Do not assume SO_PEERCRED or same UID alone establishes container identity. Test actual namespace/UID mapping and absence of socket in other workloads, including same repository/digest with different deployment. Keep no-new-privileges/capability drop; no privileged runtime or host networking. Ensure revoked grant blocks new and existing connector calls and does not automatically reactivate after restart. A host process with same privileged Unix account is part of host trust boundary, not an untrusted multi-tenant security case.

No generic preview routing for this deployment: dedicated operator-only listener or private network/SSH path, trusted TLS where deployed, no public wildcard route serving Console, no forwarded spoofed host access, direct loopback dynamic port not externally exposed. Confirm ingress restriction **before** starting/revealing admin route; a failed protection or grant results in no privileged launch/public preview. Reserve a stable operator-controlled access URL separately from generic previews; no public domain assumed. Prototype must prove Caddy generic reconciliation cannot reintroduce an unprotected route. Console is deployable by local operator even when existing Console is down. Upgrades and rollback run host-only with independently approved digest/grant and route switching; revoke old profile and sessions. No self-service privileged upgrade.

### 4.2 Sessions and abuse limits

Initial auth: separate operator password provisioned as a salted memory-hard hash, proposal Argon2id using a pinned reviewed implementation and measured resource budget; operator provisions/rotates on host; no default credentials. Hash file read-only, not baked into image. Never log login body/hash. Single account; no signup/reset/user directory; recover via host credential provisioning. Use constant-time verification with input size bounds. Design throttling globally and per trusted source; do not trust arbitrary forwarding headers. Proposed defaults: max 5 failed attempts per 10 minutes per trusted source, capped global authentication attempts, no indefinite lockout; one verification concurrency to bound hash memory. Benchmark on accepted host and tune before release.

Use 256-bit cryptographically random session IDs in secure HttpOnly SameSite=Strict host-only cookie (Path=/, no Domain), server-side in-memory session records and per-session CSRF random token returned only to authenticated app. Proposed idle expiry 30 min, absolute 8 h, max 5 simultaneous sessions, reject expired and revoke all after credential rotation or BFF restart; rate-limit activity. Exact Origin checks for state-changing requests including login/logout; never use GET for mutations. No session token in browser JS, localStorage or logs; callback-free same-origin app. Strict CSP (self assets, no inline/eval, frame-ancestors none, connect-src self), X-Content-Type-Options, no-store on authenticated API and login, referrer restriction, HTTPS enforcement at controlled ingress; dev loopback only with explicit dev flag and test credential. Security headers and private listener verified independently.

### 4.3 Threat model and acceptance

| Threat | Control / required adversarial test |
|---|---|
| Stolen Engine credential | Search image layer, frontend assets, URLs, client responses/logs, runtime env and build context; token only host connector/Engine |
| Cross-scope ID or cursor | Try wrong project/repository, mismatched operation/artifact, copied cursor; no disclosure or mutation |
| Confused deputy / proxy injection | Arbitrary URLs, encoded path traversal, duplicate headers, redirect, unsupported operations, large requests; deny |
| Ordinary workload socket access | Try mount/profile request, same-digest/repo other deployment, host-IP connection, Unix socket namespace access; deny |
| Grant race / replay / tamper | Crash between claim and launch, competing workers, revoke in-flight grant, repeat operation, digest substitution; no unauthorized runtime/route |
| Public Console exposure | Probe ordinary preview wildcard, public interfaces, direct upstream and Caddy route reconciliation; restricted or unreachable, authenticated protected path only |
| Session theft/fixation or CSRF | Login rotation, foreign Origin, missing token, cookie attributes, logout/expiry/rotation/restart; deny |
| Operator actions by compromised Console | Enforce scope/type and rate policies at connector; verify no generic runtime/host privileges or grant self-authorization |
| Ambiguous deployment acceptance | Drop response or restart during submission; same key yields prior operation; no duplicate logical operation |
| Secret leakage and error injection | Intentionally malformed responses/error payloads, HTML/script-like labels, request logs and diagnostics; safe output |
| Connector outage/revocation | Explicit offline/unknown state, bounded calls, no token fallback, host recovery without Console |

Host bootstrap/recovery procedure must record approved digest, operation/deployment identity, restricted access origin, profile and connector state; no secret in runbook/log. Simulate interrupted deploy, restarts of connector/Console/Caddy/Engine, revocation while active, failed upgrade and rollback. Must pass on real accepted Linux/Podman/Caddy host. Prototype may disprove ADR; return to design instead of relaxing isolation.

## 5. Interface specification

Proposed original, functional visual system: blue accent, neutral slate surfaces, legible contrast and status text; no decorative dashboards or branding lock-in. Desktop side navigation; mobile collapsible navigation and accessible stacked lists. Header: selected configured repository, Engine connection state and account/logout. Routes must be deep-linkable and require auth; focus management for navigation and dialog, keyboard operability, visible focus, semantic headings/tables/labels, reduced-motion support, non-color status cues, usable narrow layouts. No visual assets or CSS implementation yet.

| View/route | Required elements and actions | Truth constraints |
|---|---|---|
| /login | Password, submit, safe errors | No registration/reset links |
| /overview | Liveness, readiness, selected repository, newest loaded activity, links to operations/build | No fake worker health, global metrics or build progress |
| /repositories | Configured identity list, scope selection and links | No add/import/edit/delete |
| /operations | Status/type/date/revision/ID, page cursor, detail link, refresh | Filter loaded pages only; no fictitious totals |
| /operations/:id | Status, attempt/max, timestamps, source revision when present, operation ID, safe failure, artifact/deployment relation when known | No fabricated event timeline, logs, cancel or retry controls; status semantics as approved architecture |
| /builds | Build history, New build form (full revision), clear confirmation and operation tracking | Cannot use mutable branch name; artifact may appear after success; finite polling |
| /artifacts | Verified OCI digest/revision, verification timestamp, build detail, deploy selection | No download if unsupported; deploy eligibility validated |
| /deployments | Deployment-operation list initially; read-model detail when implemented; artifact+port review and confirmation | No live preview or health assertion before verified read model; explicitly distinguish operation/history from deployment |
| /deployments/:id | Desired/observed state, last operation, artifact, route states/generations and reconciliation observation | Null route = no known route; stale/ineligible link hidden; no stop/delete/rollback controls |
| /session | Current configured scope and logout | No secrets/admin provisioning |

Build form rejects invalid revision locally then server revalidates. Deploy dialog shows scope, exact digest/revision, port, distinct action label; prevents double submission but not rely on UI for idempotency. If previous intent unresolved, show persistent notice with recovery and history choices. Pending operations use status labels and explanatory guidance, not progress bar. Empty, loading, partial failure, unauthorized, rate-limited, stale and disconnected states specified for every view; no blank page, no misleading empty result on error. Preserve existing data only scoped to current authenticated session; clear on logout/scope change, stale entries marked. Poll visible active detail every 3 s initially, back off to 30 s under failure; pause invisible and stop terminal operation polling. Refresh deployment route observations separately when relevant. Provide manual refresh and last fetch time. Test mobile and desktop, keyboard-only and screen-reader status announcements without repetitive polling announcements.

## 6. Engineering sequence and gates

| Work package | Depends on | Acceptance outcome |
|---|---|---|
| C1 Contract fixture, typed browser/BFF client | Approved P1 | Route/method, schema, state/error mapping and idempotency tests |
| C2 Authenticated same-origin application shell | C1 | Local trusted-host dev config, session/CSRF suites, responsive routes |
| C3 Operational workflows | C1–C2 | Real test Engine build, artifact and deployment-operation flows incl lost response; browser acceptance |
| E1 Engine read endpoints | P1 review | Scoped artifact/deployment models, route freshness/HTTPS policy, contract tests |
| E2 Connector/profile/ingress prototype | P1 review | Host-side threat tests, fail-closed grant sequence and recovery demonstrated |
| C4 Full deployment console and self-hosting | C3/E1/E2 | Engine builds and deploys Console, protected operator access; actual ordinary workload management |
| R1 Release | C4 + Engine persistent-host acceptance | Reboot/restore/supervision/uncertainty, host bootstrap/rollback, documented version/digest and release review |

P1 is ready for review, not yet approved. C1/C2 can begin only after specification review; E1/E2 need design review and actual host validation. Treat January 15 as a conditional milestone, not a security deadline. No Engine PR merge or production deployment implied.

### Open implementation decisions

- Exact atomic host launch-grant reservation/claim and revocation/storage mechanism; prototype before accepting ADR.
- Exact private ingress listener/TLS and route ownership for customer's host; configuration is not available yet.
- Freshness and link policy versus actual controller behavior; verify schedule, TLS and isolation, change provisional values if needed.
- Auth hash parameters and rate limits benchmark, dependency pins/toolchain, screen visual design details.
- Engine changes after baseline must be reconciled before the integration branch is cut; existing Engine acceptance gate is still open.
