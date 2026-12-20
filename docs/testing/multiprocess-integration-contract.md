
# NEXVARIN Multi-Process Integration Test Contract

**Project:** NEXVARIN  
**Document:** Multi-Process Integration Test Contract  
**Revision:** 0.2  
**Status:** Proposed  
**Scope:** Initial controlled build-to-preview deployment lifecycle  
**Target:** GitHub Actions Linux runner

## 1. Purpose

This document defines the integration-test contract for verifying that the NEXVARIN API, operation worker, and ingress controller operate together as independent operating-system processes.

Existing component and integration tests establish individual capabilities. They do not establish that the complete executable system can accept an operation, build an artifact, deploy it, activate a preview route, recover from process failures, and shut down cleanly.

The harness must exercise the actual compiled NEXVARIN executable and its configured process modes.

It must not replace production interfaces with test-only shortcuts or weaken production validation to accommodate the test environment.

This document governs the proposed test harness. It does not approve production implementation changes or amend the status of ADR 0003.

## 2. Acceptance Objective

The primary acceptance path is:

1. An authorized client submits a build operation through the API.
2. The API validates the request and persists a durable operation.
3. The worker claims the operation.
4. The worker retrieves the registered repository revision through the normal source-checkout implementation.
5. BuildKit builds the source and exports an OCI artifact.
6. NEXVARIN validates and records the artifact.
7. The client retrieves the verified artifact through the API.
8. The client submits a separate deployment operation referencing that artifact.
9. The worker deploys the artifact through the existing rootless Podman runtime.
10. The runtime verifies application readiness and persists the canonical loopback upstream.
11. Ingress discovers the eligible deployment and provisions its missing durable route record.
12. Ingress claims the route and independently revalidates deployment eligibility.
13. Caddy receives the targeted route mutation.
14. Ingress reads back and verifies the exact active route.
15. PostgreSQL records the confirmed route observation and preview-address projection.
16. An HTTP request through Caddy reaches the deployed application and returns the expected response.

The test is accepted only when the complete path succeeds.

A successful build, running container, active database record, or successful Caddy API response alone is insufficient.

## 3. Architectural Boundaries

The harness must preserve these boundaries:

- PostgreSQL remains authoritative for durable desired state and operation history.
- The API accepts requests and manages control-plane interactions. It does not execute builds or mutate Caddy configuration.
- The operation worker executes builds and manages application deployments. It does not receive Caddy administration access.
- The ingress controller provisions missing route records and reconciles durable route state against Caddy's active configuration. It does not execute builds or manage application containers.
- BuildKit produces the OCI artifact consumed by the deployment pipeline.
- Podman deploys the artifact produced by NEXVARIN's BuildKit executor.
- Caddy proxies to the exact verified loopback upstream persisted for the deployment.
- Caddy administration remains accessible only through its permissioned Unix-domain socket.
- Application ports remain bound to loopback and must not be exposed on public host interfaces.

The harness must not replace the BuildKit-produced artifact with an image independently built by Podman.

The harness must not directly call internal Go functions to simulate successful process interaction.

## 4. Test Topology

### 4.1 NEXVARIN processes

Three independent instances of the compiled NEXVARIN executable:

| Process | Process mode | Responsibility |
|---|---|---|
| API | `api` | HTTP API and control-plane requests |
| Worker | `worker` | Durable operation execution, builds and deployments |
| Ingress | `ingress` | Route provisioning and reconciliation |

Each process receives its own environment configuration and operating-system process identity.

### 4.2 Supporting services

| Service | Purpose |
|---|---|
| PostgreSQL | Durable state, migrations, operations, deployments and routes |
| BuildKit | Rootless OCI image construction |
| Podman | Rootless application runtime |
| Caddy | Preview ingress and active-route verification |
| HTTPS Git fixture | Controlled repository source retrieval |

Every service must be isolated to the test execution. Temporary state must not be reused across independent test runs.

### 4.3 Test orchestrator

A test orchestrator supervises the complete environment.

It is responsible for:

- Provisioning dependencies and applying database migrations.
- Preparing the source fixture.
- Starting supporting services.
- Starting and observing NEXVARIN processes.
- Submitting authenticated API requests.
- Verifying durable state and externally observable behavior.
- Terminating and restarting selected processes during failure tests.
- Collecting bounded diagnostic logs.
- Cleaning up child processes, temporary directories, certificates, sockets and runtime resources.

The orchestrator must distinguish process liveness from readiness to perform assigned work.

The orchestrator is a test supervisor. Its existence does not establish that NEXVARIN has a production process supervisor.

## 5. Controlled HTTPS Git Fixture

### 5.1 Requirement

The worker's normal source-checkout implementation must retrieve a controlled, immutable Git revision through HTTPS.

The fixture must exercise the existing production repository registration, URL validation, revision validation, Git fetch and detached-checkout paths.

Production validation must not be weakened to permit local filesystem repositories, insecure HTTP, literal-IP repository URLs, localhost URLs, embedded credentials, or the Git file protocol.

### 5.2 Fixture identity

Proposed fixture hostname:

`nexvarin-fixture.test`

Proposed repository URL:

`https://nexvarin-fixture.test/fixture.git`

The hostname must resolve exclusively to loopback inside the disposable runner.

The fixture must serve HTTPS on standard port 443 because the production URL contract permits only the default HTTPS port.

The fixture must not be accessible through a public interface.

### 5.3 Certificate trust

The fixture uses a temporary test certificate issued by a test-only certificate authority.

The certificate must:

- Include the fixture hostname in its subject alternative names.
- Be valid for the complete test execution.
- Be trusted only by the worker's Git subprocess.
- Never be included in production application artifacts or configuration.
- Be removed during cleanup.

The existing Git subprocess deliberately discards arbitrary inherited environment variables and disables system and global Git configuration. Merely setting `GIT_SSL_CAINFO` in the worker's environment is therefore insufficient.

The proposed implementation is an explicit, validated source-checkout configuration option. It must pass the CA file to Git through a command-scoped configuration setting, such as `http.sslCAInfo`, while keeping certificate verification enabled.

The configuration must not:

- Re-enable arbitrary inherited Git configuration.
- Modify the runner's global trust store.
- Disable TLS verification.
- Apply the test CA to unrelated processes.

The worker-only configuration is `NEXVARIN_GIT_CA_FILE`. Leave it unset to retain Git's normal TLS trust. When set, it must be an absolute path to a readable regular PEM file (not a final-component symlink), at most 1 MiB, without group or other write permission. The operator must protect the file and its parent directories. It must contain only CA certificates; private keys and non-CA certificates are not accepted.

The worker validates and snapshots the certificates at startup. It creates a mode-0600 temporary copy outside the source checkout for each fetch, passes it through command-scoped `http.sslCAInfo` with `http.sslVerify=true`, and removes it after fetch. The copy is not added to Git's persistent configuration or the application build context. Do not set this option for the API or ingress process. A trust change requires restarting the worker. The fixture must still prove real TLS validation and immutable Git retrieval; unit tests alone do not establish that acceptance.

### 5.4 Repository contents

The fixture repository must contain:

- A minimal application with a deterministic HTTP response.
- A Dockerfile compatible with the existing BuildKit executor.
- Required application source and static assets.
- A predictable health endpoint.
- A fixture-specific expected response.

The fixture must be committed before the test begins. The test must record and use the exact immutable commit identifier.

The worker must verify that the checked-out commit matches the requested revision.

### 5.5 HTTPS server implementation

The server must provide the Git smart HTTP operations required by the existing checkout implementation.

It must:

- Serve only the fixture repository.
- Reject unexpected repository paths.
- Avoid unrestricted filesystem access.
- Avoid acting as a general-purpose Git proxy.
- Bind only to loopback.
- Use the temporary test certificate.
- Produce bounded diagnostic logs.

The initial fixture implementation uses a test-owned Go TLS HTTP server and Git's standard `http-backend` CGI handler. The server binds to IPv4 loopback on port 443 and permits only the fixed repository's read-only smart HTTP advertisement and upload-pack requests. It denies repository browsing, alternate repositories and receive-pack. The fixture produces a static Go application and scratch-based Dockerfile without fetching an application base image.

The dedicated CI test compiles the test executable, verifies the reserved hostname is not already configured, temporarily maps it to 127.0.0.1, and grants only that test executable `CAP_NET_BIND_SERVICE`. It runs as the normal CI user and cleans up the mapping and binary. The regular test suite does not start the fixture unless `NEXVARIN_HTTPS_GIT_INTEGRATION=1` is explicitly set. The integration test verifies TLS rejection without the fixture CA and real immutable checkout with it. Full API/worker/BuildKit/Podman/ingress acceptance remains separate.

Binding to port 443 must be tested with the narrowest required capability. Do not run the complete test suite as root merely to make the fixture work.

## 6. Database Fixture and API Workflow

### 6.1 Permitted database seeding

The current API does not provide project or repository registration endpoints. The harness may therefore seed only the minimum prerequisite records:

- A project owned by the configured API subject.
- A registered repository belonging to that project.

The project and repository must have the active state required by the existing operation-creation contract.

The registered repository must use the controlled HTTPS fixture URL.

The harness must not directly insert or manufacture:

- Operation records.
- Outbox events.
- Build artifacts.
- Deployment records.
- Deployment route records.
- Successful worker or ingress observations.

Those records must be created by their normal production paths.

### 6.2 Authentication

The API must be exercised using its existing static bearer authentication.

The test configures:

- `NEXVARIN_API_TOKEN`
- `NEXVARIN_API_SUBJECT`

The token must satisfy the existing minimum length and token-character validation.

The subject must own the seeded project.

The test must exercise an unauthorized request and verify that it is rejected. It must not bypass authentication or authorization by writing operations directly to PostgreSQL.

Test credentials must be generated for the test execution and must never be committed or logged.

### 6.3 Build operation

The harness submits an authenticated request to:

`POST /v1/projects/{projectId}/repositories/{repositoryId}/operations`

The request must include:

- `Authorization: Bearer <test-token>`
- `Content-Type: application/json`
- A unique `Idempotency-Key`

The build request body follows the existing operation contract:

`{"operationType":"build","sourceRevision":"<immutable-commit-id>"}`

The harness must verify durable acceptance and then observe the operation through the supported operation inspection API.

The worker must perform the actual source retrieval and BuildKit build.

### 6.4 Artifact retrieval

After the build operation reaches its successful terminal state, the harness retrieves verified artifacts through:

`GET /v1/projects/{projectId}/repositories/{repositoryId}/artifacts`

The harness must select the artifact associated with the tested build operation and verify its source revision, artifact kind, digest and verification status.

It must not obtain an artifact identity by querying internal worker memory or by manufacturing an artifact record.

### 6.5 Deployment operation

Deployment is a separate API operation.

The harness submits another authenticated request to the same repository operations endpoint using the existing deployment request contract:

`{"operationType":"deploy","artifactId":"<verified-artifact-id>","applicationPort":<fixture-port>}`

The application port must match the fixture application and satisfy the existing request validation.

The harness must observe the deployment operation through the supported API.

The deployment worker must create and update the durable deployment record through its normal execution path.

### 6.6 Operation observation

The harness may use the existing operation inspection endpoint:

`GET /v1/operations/{operationId}`

Polling must be bounded and use observable operation state. A timeout must not be interpreted as proof that an external action did not complete.

The harness must distinguish operation acceptance from operation completion.

## 7. Ingress Route Provisioning

### 7.1 Current implementation boundary

The existing route store provides `createDeploymentRoute`, which:

- Allocates a hostname beneath the configured preview suffix.
- Uses the complete deployment UUID.
- Enforces immutable route identity and hostname.
- Enforces one route per deployment.
- Uses a deployment-row lock during route creation.
- Recovers from concurrent creation through the unique deployment constraint.
- Creates a pending route record without changing Caddy configuration or the deployment preview-address projection.

The existing ingress runner claims and reconciles existing route records. It does not currently discover deployments that have no route record.

This missing production path is an implementation blocker for honest end-to-end acceptance.

### 7.2 Proposed ownership

Ingress must own preview route provisioning.

The deployment worker must remain independent of Caddy and preview-domain configuration.

The ingress process already receives the configured preview suffix. It should use that configuration when invoking the existing route-creation function.

The test must not create route records directly in PostgreSQL to bypass this missing lifecycle.

### 7.3 Proposed discovery cycle

The proposed ingress discovery cycle must:

1. Find deployments with `desired_state = active`.
2. Require `observed_state = ready`.
3. Require that the deployment is not deleted.
4. Require a non-null persisted upstream address.
5. Exclude deployments that already have a route record.
6. Select candidates deterministically and process them in bounded batches.
7. Call `createDeploymentRoute` with the deployment's project, repository and deployment identities and the configured preview suffix.
8. Allow the existing route store to enforce ownership, immutable identity and idempotency.
9. Claim due routes through the existing durable lease mechanism.
10. Reconcile each claimed route through the existing Caddy adapter.

The discovery query is a candidate selector, not authorization to install a route.

The route-creation transaction must remain responsible for validating deployment ownership and desired-state eligibility.

### 7.4 Concurrency and state changes

The current ingress runner obtains a PostgreSQL advisory lock scoped to the configured Caddy server before processing a route.

The proposed discovery cycle should run within that existing per-server controller scope.

The existing unique constraint and idempotent route-creation function remain necessary because database uniqueness must not depend solely on an advisory lock.

Discovery and route creation must not hold deployment or route row locks across Caddy Admin API calls.

The existing reconciliation preflight must remain authoritative before external mutation. It rechecks:

- Route identity and desired generation.
- Lease ownership.
- Deployment desired state.
- Deployment observed state.
- Deletion state.
- Current verified upstream address.

If deployment readiness or upstream state changes after discovery, ingress must not activate a route using the stale snapshot.

The database trigger that advances route generations remains a wake-up mechanism for routes that already exist. Periodic discovery is separately responsible for finding eligible deployments without route records.

### 7.5 Activation requirements

Ingress may install a route only when the existing reconciliation eligibility conditions hold.

It must:

- Read the current Caddy configuration scope and ETag.
- Apply only the intended NEXVARIN-owned route mutation.
- Read back the active configuration.
- Verify the exact route identity, hostname and upstream.
- Record the confirmed observation against the correct generation.
- Update the deployment preview-address projection only after verified activation.

Unrelated operator-owned Caddy configuration must remain unchanged.

## 8. Process Configuration and Startup

The harness must use the actual process-selection mechanism:

- `NEXVARIN_PROCESS=api`
- `NEXVARIN_PROCESS=worker`
- `NEXVARIN_PROCESS=ingress`

Each process receives only the environment variables required for its responsibility.

### API

The API receives its database configuration, listener configuration and test authentication credentials.

The test uses the existing API authorization and request contracts.

The API's existing `/health/live` and `/health/ready` endpoints may be used for API liveness and database readiness. Database readiness does not prove that the worker or ingress process is ready.

### Worker

The worker receives:

- Database configuration.
- BuildKit executable and address.
- Artifact directory.
- Podman executable and required runtime configuration.
- The explicitly configured Git fixture CA file.
- Existing worker identity and lease configuration where applicable.

The worker must use the normal registered repository and immutable revision path.

### Ingress

The ingress process receives:

- Database configuration.
- Caddy Unix socket path.
- Configured Caddy server name.
- Preview hostname suffix.
- Ingress worker identity.

It must use the existing Caddy adapter and route reconciler.

It must not receive BuildKit or Podman administrative capabilities.

### Startup sequence

The orchestrator must:

1. Create the isolated temporary workspace.
2. Start PostgreSQL.
3. Apply and verify database migrations.
4. Create the controlled Git fixture.
5. Start the HTTPS Git fixture and verify TLS and repository access.
6. Start rootless BuildKit and verify worker availability.
7. Start Caddy with an isolated configuration and Unix administration socket.
8. Verify the Caddy server and NEXVARIN namespace anchor.
9. Seed the minimum project and repository records.
10. Start the API and verify API readiness.
11. Start the worker and verify process liveness.
12. Start ingress and verify process liveness.
13. Confirm that all three processes remain alive before submitting operations.

Worker and ingress do not currently expose dedicated readiness endpoints. The harness must not invent them or redefine API readiness.

Their readiness must be established through actual behavior and the end-to-end acceptance path.

Readiness checks must use observable behavior rather than fixed sleeps. Timeouts must produce bounded diagnostics.

### Executable integration gates

The initial orchestrator implementation in `engine_multiprocess_integration_test.go` supervises separately compiled engine processes, uses bounded process diagnostics and verifies graceful termination. It rejects a disposable test database containing preexisting operations, deployments or routes, supplies separate process environments, and uses the existing pinned Caddy fixture. The normal CI process-supervision gate starts API and ingress, proves real HTTP liveness/database readiness, exercises unauthorized and authenticated API requests, and stops the processes using SIGTERM. Ingress liveness alone is not route readiness.

The separate, opt-in `TestEngineMultiProcessBuildIntegration` adds the real controlled HTTPS fixture, launches isolated rootless BuildKit via RootlessKit, waits for an actual BuildKit worker, starts API/worker/ingress, and submits an authenticated immutable build through HTTP. It verifies idempotency, operation completion, artifact discovery through HTTP and the SHA-256 digest of the stored OCI archive. It seeds only the project and repository; no operation or artifact is directly manufactured.

The build gate requires `NEXVARIN_ENGINE_BUILD_INTEGRATION=1`, the controlled HTTPS fixture environment, the compiled engine path in `NEXVARIN_ENGINE_TEST_BINARY`, `TEST_DATABASE_URL`, `CADDY_TEST_BINARY`, and absolute executable paths in `NEXVARIN_TEST_ROOTLESSKIT`, `NEXVARIN_TEST_BUILDKITD`, `NEXVARIN_TEST_BUILDCTL` and `NEXVARIN_PODMAN_PATH`. The runner must provide the required rootless user namespaces and slirp4netns. BuildKit is launched without the no-process-sandbox option. The dedicated `engine-build.yml` CI workflow provisions BuildKit v0.35.2 and RootlessKit v3.3.0 using pinned SHA-256 archive digests from official release asset metadata; Caddy v2.11.9 is verified using its signed checksum manifest. It applies the migrations to a disposable PostgreSQL service, grants only the fixture test executable the low-port binding capability, checks rootless Podman, enables the opt-in test, requires an explicit PASS result, and cleans up runner-owned configuration. The build-only acceptance test passed in dedicated GitHub Actions run 7. The workflow now separately gates real API-driven deployment of the verified OCI archive, then preview activation and live HTTP proxy verification. The deployment and preview gates passed in run 15. Run 16 added graceful worker and ingress restarts. Run 18 exercised an admin HTTP 503, a lost mutation acknowledgement and an ingress crash. The fixture uses private VFS storage and explicit HTTP Host headers on loopback. See the [engine runbook](../operations/engine.md) for operating limits and recovery steps.

The API recovery gate routes child database connections through a private loopback TCP relay. Supply a PostgreSQL URL with an explicit 127.0.0.1 host and port. The fixture pool retains its direct connection. The relay closes existing connections and rejects new ones while the test checks readiness, write rejection and process exits. The test then restores connectivity, supervises worker and ingress restarts, and runs the API restart and replay checks.

The deployment gate also interrupts two separate operations immediately before and after a detached Podman run. The wrapper waits for the real command to succeed in the second case. The replacement worker waits for real lease expiry. Both operations enter reconciliation with one attempt. The absent instance remains unpublished. The healthy instance must retain its original container ID and serve its preview through Caddy after verified adoption. The harness inspects the isolated runtime before and after recovery and replays each original idempotency key.

The preview gate interposes a Unix socket on the ingress admin path only. It withholds the first successful mutation response until the controller is killed. The replacement must discover the existing route after lease expiry, without a second write. The harness independently checks live configuration, hostname isolation and the durable route identity.

The build-only gate injects a database error when the running worker attempts to promote its published archive. Recovery must verify the original archive, preserve one execution attempt and produce one audited recovery event. The deployment and preview gates independently exercise normal registration.

## 9. End-to-End Acceptance

### 9.1 API acceptance

Verify that:

- Valid authenticated requests are accepted.
- Unauthorized requests are rejected.
- Project ownership and repository membership are enforced.
- Idempotency replay does not create another logical operation.
- Operation creation is durable.
- The operation can be observed through the supported API.

### 9.2 Source retrieval and build

Verify that the worker:

- Claims the durable build operation.
- Retrieves the registered fixture repository through HTTPS.
- Verifies the requested immutable revision.
- Uses the controlled CA without weakening TLS verification.
- Builds through the existing BuildKit executor.
- Exports the OCI artifact.
- Passes the artifact through the existing archive validation.
- Persists the expected artifact identity and metadata.

The test must establish that the deployed artifact originated from the expected fixture revision.

### 9.3 Artifact-to-deployment path

Verify that the worker:

- Receives the deployment operation through the durable queue.
- Loads the verified BuildKit-produced artifact.
- Deploys that artifact through the existing rootless Podman runtime.
- Persists the deployment lifecycle state.
- Binds the application only to the required loopback interface.
- Verifies application readiness through the configured health check.
- Persists the canonical verified upstream address.

The test must inspect actual runtime configuration. A successful HTTP response alone does not prove loopback-only exposure.

### 9.4 Route provisioning and activation

Verify that ingress:

- Discovers the ready deployment without an existing route record.
- Provisions its route through `createDeploymentRoute`.
- Does not seed or directly insert the route in the test database.
- Claims the route through the durable lease mechanism.
- Revalidates current deployment eligibility.
- Reads and conditionally mutates the intended Caddy namespace.
- Verifies the active configuration by read-back.
- Records the confirmed route generation and observation.
- Updates the preview-address projection only after verified activation.

### 9.5 External request acceptance

The orchestrator sends an HTTP request through Caddy using the expected preview hostname.

It must verify:

- The request reaches Caddy through the configured listener.
- The hostname selects the intended NEXVARIN route.
- The request reaches the expected loopback application upstream.
- The application returns the fixture-specific response.
- The route identity, deployment identity and database observation correspond to the same deployment.

A direct request to the Podman upstream does not satisfy this criterion.

## 10. Process Supervision and Failure Recovery

The harness must verify the process restart contract without claiming to validate a production service manager.

The test orchestrator must be capable of terminating a child process, detecting its exit and restarting it with the intended configuration.

### API termination

Terminate the API while worker and ingress remain running.

Verify that the API exits, the other processes remain operational, the orchestrator detects the exit, and restarting the API restores request handling without losing durable state.

### Worker termination

Terminate the worker during a build or deployment.

Verify that:

- The operation is not falsely reported as successful.
- Durable state remains recoverable.
- Restarting the worker allows the existing retry and recovery mechanisms to operate.
- An uncertain runtime outcome is reconciled before another action is attempted.
- No untracked duplicate deployment remains.

The test must distinguish termination before an external action from termination after an external action may already have completed.

### Ingress termination

Terminate ingress during route reconciliation.

Verify that:

- The process exits.
- Durable route state remains recoverable.
- Caddy configuration is inspected after restart.
- The controller converges to the latest desired route generation.
- An uncertain mutation does not produce an unsafe blind replay.
- Preview-address state is not advanced without verified active configuration.

### Caddy unavailability

Make the Caddy administration service unavailable during reconciliation.

Verify that ingress does not record an unverified activation or removal, the route remains recoverable, and the controller resumes after Caddy becomes available.

### PostgreSQL unavailability

Interrupt database access while processes are running.

Verify that processes do not falsely report durable operations as completed, database failures follow the existing process error contract, and recovery does not create duplicate or inconsistent operations.

### Shutdown and cancellation

Send SIGTERM to each process.

Verify that:

- The process receives cancellation.
- Active work follows its documented cancellation and recovery behavior.
- Database connections and external clients are released.
- The process exits within its defined shutdown bound.
- No test-owned child process remains unintentionally active.

The existing shutdown timeout is an acceptance boundary.

## 11. Failure Injection and Determinism

Failure tests must be repeatable.

The orchestrator must control the point at which a process is terminated or a dependency becomes unavailable.

It must avoid arbitrary timing assumptions.

Where an external operation has an uncertain outcome, the test must inspect the authoritative external state before deciding whether an action completed.

A timeout is not proof that an operation did not complete.

Assertions must preserve the distinction between:

- Desired database state.
- Observed database state.
- Actual BuildKit artifact state.
- Actual Podman runtime state.
- Actual Caddy active configuration.

Each claim must be verified against the appropriate source of truth.

## 12. Cleanup and Resource Ownership

Every resource created by the harness must have an explicit owner and cleanup path.

The orchestrator must track:

- NEXVARIN child process IDs.
- BuildKit process and state directory.
- PostgreSQL test instance or service lifecycle.
- Podman containers and images created by the test.
- Caddy process and configuration directory.
- Unix-domain sockets.
- HTTPS fixture server.
- Temporary Git repository.
- Temporary certificates and trust material.
- Artifact directories and logs.
- Temporary hostname configuration.

Cleanup must run after assertion failures, unexpected child exits, dependency startup failures, timeouts and restart failures.

Cleanup must not terminate unrelated runner processes or delete unrelated Podman resources.

Resources must be identified by test-owned names or isolated directories rather than broad system-wide cleanup commands.

Cleanup failures must be reported separately from the original test failure.

## 13. Security Requirements

The integration environment is disposable and must not weaken production boundaries.

The following are prohibited:

- Disabling Git TLS verification.
- Weakening production repository URL validation.
- Enabling Git file-protocol checkout in production.
- Inheriting arbitrary Git configuration into the restricted subprocess.
- Exposing the Caddy administration API on a public interface.
- Giving the worker Caddy administration access.
- Giving application containers access to host administrative sockets.
- Publishing application ports on public host interfaces.
- Using privileged application containers as a workaround for rootless runtime failures.
- Using BuildKit's `--oci-worker-no-process-sandbox` as a workaround.
- Disabling system-wide AppArmor user namespace restrictions without a separate security decision.
- Reusing production credentials or certificates.
- Treating the disposable CI runner's security configuration as a production deployment recommendation.

The existing RootlessKit-specific AppArmor exception is limited to disposable GitHub-hosted Linux CI. The separate build acceptance workflow proposes the same narrowly scoped user-namespace allowance for a dedicated root-owned executable at `/usr/local/libexec/nexvarin-ci-engine/rootlesskit`. It checks that Ubuntu's system-wide user namespace restriction remains enabled, refuses preexisting profile or executable paths, and removes its own profile and executable during unconditional cleanup. Its `unconfined` profile semantics must not be represented as a restrictive sandbox. This extension requires review before merging the draft PR; it is not a production configuration or a permission to disable AppArmor globally.

Any changes to test-runner security policy must be documented and reviewed independently.

## 14. CI Workflow Boundaries

The multi-process integration harness must initially run in a dedicated workflow.

The existing main NEXVARIN validation workflow must remain independently useful.

The dedicated workflow must:

- Run on a supported Linux runner.
- Pin external binary versions.
- Verify downloaded release artifacts.
- Resolve Go dependencies before running integration tests.
- Use isolated temporary resources.
- Run the complete integration test with an explicit opt-in environment variable.
- Preserve bounded logs and relevant failure diagnostics.
- Enforce a bounded overall timeout.
- Clean up resources through unconditional cleanup steps.

The harness must not silently skip required acceptance tests and report success.

A skipped test must be distinguishable from a passed test.

The workflow must report whether the test actually exercised the complete build-to-preview path.

## 15. Acceptance Matrix

| ID | Acceptance requirement | Required evidence |
|---|---|---|
| MP-01 | All three processes start | Actual child process identities and process-specific checks |
| MP-02 | API persists an authorized build operation | API response and durable operation record |
| MP-03 | Worker retrieves exact source revision | HTTPS checkout and immutable commit verification |
| MP-04 | BuildKit produces OCI artifact | Artifact validation and digest |
| MP-05 | Artifact is retrieved through API | Authenticated artifact response |
| MP-06 | Worker deploys the BuildKit artifact | Runtime inspection and deployment record |
| MP-07 | Application becomes ready | Actual health-check result |
| MP-08 | Ingress discovers and provisions missing route | Discovery evidence and route record created through production function |
| MP-09 | Ingress activates the route | Caddy active-configuration read-back |
| MP-10 | Preview request reaches application | HTTP request through Caddy and expected response |
| MP-11 | API restart is recoverable | Successful request after restart |
| MP-12 | Worker restart is recoverable | Durable operation convergence |
| MP-13 | Ingress restart is recoverable | Route convergence against actual Caddy state |
| MP-14 | Caddy outage is recoverable | Verified route activation after restoration |
| MP-15 | Database outage is handled safely | No false durable success or duplicate operation |
| MP-16 | SIGTERM is bounded | Process exit and resource release |
| MP-17 | Cleanup is complete | No test-owned orphan processes or resources |
| MP-18 | Security boundaries remain intact | Socket, listener, network and privilege inspection |

The complete integration test is accepted only when all mandatory acceptance criteria pass.

## 16. Implementation Sequence

Implementation must proceed through independently reviewable increments.

1. Review and approve this contract revision.
2. Resolve the ingress-owned route-discovery design against the current database and controller locking model.
3. Define and review the explicit Git CA configuration interface.
4. Verify the HTTPS Git fixture server and port-443 binding approach.
5. Implement the isolated HTTPS Git fixture.
6. Implement the bounded test orchestrator and resource ownership model.
7. Prove independent API, worker and ingress startup and shutdown.
8. Prove authenticated API-to-worker build execution.
9. Prove artifact retrieval and the separate deployment operation.
10. Implement and verify ingress discovery and route provisioning.
11. Prove BuildKit artifact-to-Podman deployment.
12. Prove route activation and a real HTTP request through Caddy.
13. Add process restart and dependency failure scenarios.
14. Complete security and cleanup verification.
15. Record final acceptance evidence.

Each change must be inspected against the current repository before implementation.

Production changes require separate justification and review. The harness must not be implemented around a missing production capability.

## 17. Explicit Non-Goals

This harness does not establish:

- Production deployment readiness.
- Production service-manager configuration.
- Production multi-host orchestration.
- Multi-node availability.
- Arbitrary untrusted customer workload isolation.
- Public DNS or public TLS readiness.
- Production capacity or performance limits.
- Production recovery-time objectives.
- Security certification.
- Full infrastructure autonomy.

A successful GitHub Actions run demonstrates the tested behavior in that controlled runner environment only.

## 18. Open Questions

The following must be resolved before the corresponding implementation begins:

1. Which HTTPS Git server mechanism can expose `git http-backend` safely on loopback port 443 without unnecessary dependencies?
2. Can the fixture bind port 443 using a narrowly scoped capability without running the test suite with elevated privileges?
3. What exact validated configuration interface should pass a CA file to the restricted Git subprocess?
4. Does the proposed ingress discovery query and bounded provisioning cycle preserve fairness and recovery under repeated failures?
5. Does the existing per-Caddy advisory lock provide the intended serialization when discovery and route creation are added?
6. What exact API request and response sequence will the harness use for operation creation, artifact retrieval and deployment?
7. Which existing fixture helpers can be reused without bypassing actual process boundaries?
8. How will the orchestrator distinguish process liveness from readiness for worker and ingress?
9. How will the test identify and remove only resources created by its own Podman and Caddy instances?
10. Which failure-injection points can be made deterministic without adding test-only production behavior?

These questions must be answered through source inspection and focused experiments before the corresponding implementation begins.

## 19. Governing Principle

The harness must test NEXVARIN as an operating system of cooperating processes, not as a collection of isolated Go functions.

A capability is accepted only when its behavior is observable through the appropriate real interface, its durable state is correct, its failure behavior is recoverable, and its resource boundaries remain intact.

The objective is evidence of a working end-to-end lifecycle—not a green workflow produced by bypassing the system being tested.
