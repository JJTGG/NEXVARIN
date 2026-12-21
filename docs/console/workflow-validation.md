# Console P3 — core operational workflow delivery

Based on foundation commit `b08775ee9e340b712467dfbf8dc7ec1814487992` and the approved P1 contract. Dedicated `console/workflows` branch.

## Implemented

- Exact, scope-bound build/deploy POST with session, origin and CSRF enforcement, strict JSON object and key validation; no cancellation, cleanup or manual reconciliation actions.
- Immutable full Git revision input; verified artifact selection with a bounded authenticated discovery scan (five pages of 100), linked succeeded build and matching revision; explicit review of artifact digest, commit and port.
- One high-entropy idempotency key per confirmed intent, stored with nonsecret canonical request/scope/time in tab sessionStorage before sending. Same-key manual recovery survives page refresh and authentication expiry. Receipt is cleared only on validated acceptance or explicit abandonment. Closing the browser may lose the receipt; this is not cross-tab/cross-device durable storage.
- Exact Engine 202/new and 200/replay semantics; invalid success, timeout or 5xx remains uncertain, and 409 preserves the receipt. No automatic new-key retry. Read-model eligibility preflight is only used when offering a new deployment, never required again for a recovery: the Engine's create transaction resolves existing keys before validating verified artifact scope for new operations; its worker performs authoritative eligibility and runtime verification. No client flag bypasses Engine authorization.
- Live operation-detail refresh every three seconds when active and visible, backoff to 30 seconds after failure, terminal/unknown status stops polling. No invented progress, preview availability or workload health.

## Verification plan and evidence

Local Go race tests, vet, TypeScript, ESLint and embedded build pass. Local Playwright HTTP fixture suite: 3 tests pass, including intentionally dropping the already accepted build response, reloading, recovering the identical key/body/operation ID, and dropping a selected verified-artifact deployment response, signing out and recovering the same deployment after reauthentication. The fixture is not runtime evidence.

CI runs the same browser suite against the compiled real Engine API and disposable migrated PostgreSQL (seeded artifact/read rows, real durable operation submissions). A separate opt-in test-only adapter routes the existing real HTTPS Git/BuildKit/Podman deployment acceptance build and deploy submissions through authenticated Console BFF. Existing Engine runtime/artifact/crash-recovery assertions remain independent; no production Engine sources or migrations changed. Check workflow results for this commit before declaring P3 acceptance.

## Boundaries

Still development-loopback only. Exact artifact/deployment detail and route/preview models, reviewed failure mappings, trusted connector, privileged launch grant, private ingress/TLS, and real persistent-host acceptance remain open; no live route or runtime status presented. No production deployment or merge is implied.
