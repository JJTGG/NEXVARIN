# Console P4a — deployment read-model extension

P3 baseline: 2040b3fd19f7c685f7eb875dd7270d904b07ad9e. Both Console and actual Engine BuildKit/Podman/Caddy acceptance runs succeeded.

This dedicated Engine change/integration branch implements the approved E1 read contract:
- GET exact verified artifact, scoped deployment list and detail, and exact lastOperationId filter. Ownership and active repository are checked in the same read-only repeatable-read transaction as the read. Deployment history uses created_at/id ordering and a scope/filter-bound opaque cursor. Cursor is not a credential.
- Route is optional, generations are decimal strings; only explicitly allowlisted error codes leave the Engine (unknown codes map to "unknown"). Runtime references, raw error details and upstream addresses never leave this model.
- Console BFF validates scope, DTOs and identifiers, provides exact artifact preflight and deployment pages/detail with distinct recorded desired/runtime/route states. Operational linkage uses exact lastOperationId, not guessed IDs. Browser displays recorded data and fetch timestamp, not live health.
- Preview links are disabled unconditionally at both Engine and BFF; no production HTTPS policy or live health probe exists. No privileged launch, connector, restricted ingress or production authentication change. Existing P3 idempotency recovery remains separate from mutable artifact preflight.

Validation: local Go compile/cursor unit test, Console race/vet/browser suite, and frontend validation; PostgreSQL-dependent Engine integration coverage and real API browser coverage run in GitHub Actions on this branch. The disposable seeded read rows are not live workload evidence. See CI before declaring acceptance. The secure connector, grant claim/revocation and private ingress remain P4b; real accepted Linux host required for final proof.
