# Console integration notes

The first Console can support an operator on one configured project and repository. This is a proposal for review. No UI or public authentication scheme has been selected.

## Available workflows

Use the [OpenAPI contract](../../api/openapi.yaml) with the route registrations in main.go.

| Screen | Engine calls | Behaviour |
|---|---|---|
| Connection | GET /health/live and /health/ready | Show process liveness and database readiness separately. Neither proves application health. |
| Activity | GET /v1/projects/{projectId}/repositories/{repositoryId}/operations | Follow the returned cursor. Keep operation identity across refreshes. |
| Operation detail | GET /v1/operations/{operationId} | Show attempts, timestamps, status and sanitized failure summary. Stop polling terminal operations. |
| Build | POST to the repository operations collection | Submit operationType build with sourceRevision set to the full immutable commit ID. |
| Artifacts | GET /v1/projects/{projectId}/repositories/{repositoryId}/artifacts | Match buildOperationId and digest. Wait for build success before offering deployment. |
| Deploy | POST to the repository operations collection | Submit operationType deploy, artifactId and integer applicationPort. Track deployment separately from its build. |

Keep the Engine bearer token on a trusted server. Browser sessions require separate authentication and authorization. The bootstrap identity maps to one operator. Never distribute it to browser clients or use it as a multi-user authorization model.

Generate one Idempotency-Key per intended submission. On transport uncertainty, reuse that key and identical payload. Treat HTTP 202 as accepted. HTTP 200 with Idempotency-Replayed returns the existing operation. Surface a conflict for changed intent. Never auto-submit a new operation from needs_reconciliation.

## Interface gaps

The current API lacks project and repository enumeration, operation history events, deployment detail and route convergence. Start with configured IDs. Do not show a working preview URL based on operation success alone. A future owner-authorized read model should include deployment ID, desired and observed state, route hostname, desired and observed generations, last check and safe error codes. Exclude lease tokens, private paths and runtime addresses.

Cancellation is marked planned in OpenAPI. Keep cancellation, cleanup and manual reconciliation controls unavailable pending implementation and acceptance. No direct database, Podman or Caddy access belongs in the browser.

## Acceptance scenarios

Exercise unauthorized access, wrong project, expired session, empty lists, pagination, duplicate submission, request timeout, retry_wait, needs_reconciliation, delayed artifact visibility, unavailable dependencies and restored connectivity. Require separate confirmation before deploying an artifact.
