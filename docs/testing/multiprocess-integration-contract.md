
# NEXVARIN Multi-Process Integration Test Contract

**Project:** NEXVARIN  
**Document:** Multi-Process Integration Test Contract  
**Revision:** 0.1  
**Status:** Proposed  
**Scope:** Initial controlled build-to-preview deployment lifecycle  
**Target:** GitHub Actions Linux runner

## 1. Purpose

This document defines the integration-test contract for verifying that the NEXVARIN API, operation worker, and ingress controller operate together as independent operating-system processes.

Existing component and integration tests establish important individual capabilities. They do not establish that the complete executable system can accept an operation, build an artifact, deploy it, activate a preview route, recover from process failures, and shut down cleanly.

The integration harness must exercise the actual compiled NEXVARIN executable and its configured process modes.

It must not replace production interfaces with test-only shortcuts or weaken production validation to accommodate the test environment.

This document governs the proposed test harness. It does not approve changes to production architecture, deployment configuration, or security policy.

## 2. Acceptance Objective

The primary acceptance path is:

1. An authorized client submits a build or deployment request through the API.
2. The API validates the request and persists a durable operation.
3. The worker claims the operation.
4. The worker retrieves the registered repository revision through the normal source-checkout implementation.
5. BuildKit builds the source and exports an OCI artifact.
6. NEXVARIN validates and records the artifact.
7. The worker deploys that artifact through the existing rootless Podman runtime.
8. The runtime health check confirms the application is ready.
9. Durable deployment and route state becomes eligible for ingress activation.
10. The ingress process claims the route and revalidates current desired state and deployment eligibility.
11. Caddy receives the targeted route mutation.
12. The ingress controller reads back and verifies the exact active route.
13. PostgreSQL records the confirmed route observation and preview-address projection.
14. An HTTP request through Caddy reaches the deployed application and returns the expected response.

The test is accepted only when the complete path succeeds.

A successful build, running container, active database record, or successful Caddy API response alone is insufficient.

## 3. Architectural Boundaries

The harness must preserve these boundaries:

- PostgreSQL remains authoritative for durable desired state and operation history.
- The API accepts requests and manages control-plane interactions. It does not execute builds or mutate Caddy configuration.
- The operation worker executes builds and manages application deployments. It does not receive Caddy administration access.
- The ingress controller reconciles durable route state against Caddy's active configuration. It does not execute builds or manage application containers.
- BuildKit produces the OCI artifact consumed by the deployment pipeline.
- Podman deploys the artifact produced by NEXVARIN's BuildKit executor.
- Caddy proxies to the exact verified loopback upstream persisted for the deployment.
- Caddy administration remains accessible only through its permissioned Unix-domain socket.
- Application ports remain bound to loopback and must not be exposed on public host interfaces.

The harness must not replace the BuildKit-produced artifact with an image independently built by Podman.

The harness must not directly call internal Go functions to simulate successful process interaction.

## 4. Test Topology

The test environment contains:

### 4.1 NEXVARIN processes

Three independent instances of the compiled NEXVARIN executable:

| Process | Process mode | Responsibility |
|---|---|---|
| API | `api` | HTTP API and control-plane requests |
| Worker | `worker` | Durable operation execution, builds and deployments |
| Ingress | `ingress` | Durable deployment-route reconciliation |

Each process receives its own environment configuration and operating-system process identity.

The processes may share the same test database and host network namespace, subject to their existing connection and security contracts.

### 4.2 Supporting services

| Service | Purpose |
|---|---|
| PostgreSQL | Durable state, migrations, operations, deployments and routes |
| BuildKit | Rootless OCI image construction |
| Podman | Rootless application runtime |
| Caddy | Preview ingress and active-route verification |
| HTTPS Git fixture | Controlled repository source retrieval |

Every service must be isolated to the test execution.

Temporary state must not be reused across independent test runs.

### 4.3 Test orchestrator

A test orchestrator supervises the complete environment.

It is responsible for:

- Provisioning dependencies.
- Applying database migrations.
- Preparing the source fixture.
- Starting supporting services.
- Starting and observing NEXVARIN processes.
- Submitting authenticated API requests.
- Verifying durable state and externally observable behavior.
- Terminating and restarting selected processes during failure tests.
- Collecting bounded diagnostic logs.
- Cleaning up child processes, temporary directories, certificates, sockets and runtime resources.

The orchestrator must distinguish a child process that started from one that is actually ready to perform its assigned work.

## 5. Controlled HTTPS Git Fixture

### 5.1 Requirement

The worker's normal source-checkout implementation must retrieve a controlled, immutable Git revision through HTTPS.

The fixture must use the existing production repository registration, URL validation, revision validation, Git fetch and detached-checkout paths.

Production validation must not be weakened to permit local filesystem repositories, insecure HTTP, literal-IP repository URLs, localhost URLs, or embedded credentials.

### 5.2 Fixture identity

The proposed fixture hostname is:

`nexvarin-fixture.test`

The proposed repository URL is:

`https://nexvarin-fixture.test/fixture.git`

The hostname must resolve exclusively to loopback inside the disposable runner.

The fixture must serve HTTPS on the standard port 443 because the production URL contract permits only the default HTTPS port.

The fixture must not be accessible through a public interface.

### 5.3 Certificate trust

The fixture uses a temporary test certificate issued by a test-only certificate authority.

The certificate must:

- Include the fixture hostname in its subject alternative names.
- Be valid for the complete test execution.
- Be installed only into the worker process's Git trust configuration.
- Never be included in production application artifacts or configuration.
- Be removed during cleanup.

The worker's Git process must receive the appropriate CA configuration through a narrowly scoped environment variable or equivalent supported mechanism.

The harness must not disable TLS certificate verification.

The harness must not globally replace or weaken the runner's system trust store.

### 5.4 Repository contents

The fixture repository must contain:

- A minimal application with a deterministic HTTP response.
- A Dockerfile compatible with the existing BuildKit executor.
- Any required application source and static assets.
- A predictable health endpoint.
- A fixture-specific expected response.

The fixture must be committed to Git before the test begins.

The test must record and use the exact immutable commit identifier.

The worker must verify that the checked-out commit matches the requested revision through its existing checkout implementation.

The fixture must not change during a test run.

### 5.5 HTTPS server implementation

The server must provide the Git smart HTTP operations required by the existing checkout implementation.

The selected implementation must:

- Serve only the fixture repository.
- Reject unexpected repository paths.
- Avoid unrestricted filesystem access.
- Avoid acting as a general-purpose Git proxy.
- Bind only to loopback.
- Use the temporary test certificate.
- Produce bounded diagnostic logs.

The specific HTTP server and CGI integration mechanism remain an implementation choice until its operational and security requirements have been verified.

The harness must not introduce an unreviewed third-party Git server dependency merely for convenience.

## 6. Process Configuration

The harness must use the actual process-selection mechanism.

The three child processes must be started with:

`NEXVARIN_PROCESS=api`

`NEXVARIN_PROCESS=worker`

`NEXVARIN_PROCESS=ingress`

Each process receives only the environment variables required for its responsibility.

### API

The API process receives its database configuration and required authentication and listener configuration.

The test must use the existing API authorization contract.

It must not bypass authentication by inserting operations directly into PostgreSQL.

### Worker

The worker receives:

- Database configuration.
- BuildKit executable and address.
- Artifact directory.
- Podman executable and required runtime configuration.
- Controlled Git fixture trust configuration.
- Existing worker identity and lease configuration where applicable.

The worker must use the normal registered repository and immutable revision path.

### Ingress

The ingress process receives:

- Database configuration.
- Caddy Unix socket path.
- Configured Caddy server name.
- Preview hostname suffix.
- Ingress worker identity.

The ingress process must use the existing Caddy adapter and route reconciler.

It must not receive BuildKit or Podman administrative capabilities.

### Configuration isolation

Secrets, credentials, and test-only trust material must not be written to committed workflow files or logged.

The harness must not reuse production credentials.

## 7. Startup Ordering

The orchestrator must start dependencies before the NEXVARIN processes.

The proposed startup sequence is:

1. Create the isolated temporary workspace.
2. Start PostgreSQL.
3. Apply and verify database migrations.
4. Create the controlled Git fixture.
5. Start the HTTPS Git fixture and verify TLS and repository access.
6. Start rootless BuildKit and verify worker availability.
7. Start Caddy with an isolated configuration and Unix administration socket.
8. Verify the Caddy server and NEXVARIN namespace anchor.
9. Start the API process and verify readiness.
10. Start the worker process and verify process health.
11. Start the ingress process and verify process health.
12. Confirm all three processes remain alive before submitting operations.

Readiness must be based on observable behavior rather than fixed sleeps.

A timeout must produce a bounded diagnostic failure containing the relevant process or service logs.

## 8. End-to-End Acceptance

### 8.1 API acceptance

The orchestrator submits an authenticated request through the real API.

It verifies:

- The API accepts the valid request.
- The operation receives a durable identity.
- The operation is persisted in PostgreSQL.
- Invalid or unauthorized requests are rejected.
- The operation can be observed through the supported API contract.

### 8.2 Source retrieval and build acceptance

The worker must:

- Claim the durable operation.
- Retrieve the registered fixture repository through HTTPS.
- Verify the requested immutable revision.
- Build the fixture through the existing BuildKit executor.
- Export the OCI artifact.
- Pass the artifact through the existing OCI archive validation.
- Persist the expected artifact identity and metadata.

The test must establish that the deployed artifact originated from the expected fixture revision.

### 8.3 Deployment acceptance

The worker must:

- Consume the BuildKit-produced OCI artifact.
- Deploy it using the existing rootless Podman runtime.
- Persist the deployment lifecycle state.
- Bind the application only to the required loopback interface.
- Verify application readiness through the configured health check.

The test must inspect the actual runtime configuration and not infer loopback-only exposure from a successful HTTP response.

### 8.4 Ingress acceptance

The ingress controller must:

- Discover the durable route requiring reconciliation.
- Claim the current route generation.
- Revalidate lease ownership and deployment eligibility.
- Read the current Caddy configuration scope and ETag.
- Apply only the intended NEXVARIN-owned route mutation.
- Read back the active configuration.
- Verify the exact route identity, hostname and upstream.
- Record the confirmed observation against the correct generation.
- Update the deployment preview-address projection only after verified activation.

The test must verify that unrelated operator-owned Caddy configuration remains unchanged.

### 8.5 External request acceptance

The orchestrator must send an HTTP request through Caddy using the expected preview hostname.

It must verify:

- The request reaches Caddy through the configured listener.
- The hostname selects the intended NEXVARIN route.
- The request reaches the expected loopback application upstream.
- The application returns the fixture-specific response.
- The route identity and database observation correspond to the same deployment.

A direct request to the Podman upstream does not satisfy this acceptance criterion.

## 9. Process Supervision and Failure Recovery

The harness must verify the restart contract without claiming to validate a production service manager.

The orchestrator is a test supervisor. It must be capable of terminating a child process, detecting its exit and restarting it with the intended configuration.

The following scenarios are required.

### 9.1 API termination

Terminate the API process while worker and ingress remain running.

Verify that:

- The API process exits.
- The worker and ingress remain operational.
- The orchestrator detects the API exit.
- Restarting the API restores request handling.
- Existing durable operations and route state remain intact.

### 9.2 Worker termination

Terminate the worker during a build or deployment operation.

Verify that:

- The worker exits.
- Durable operation state is not falsely reported as successful.
- Restarting the worker allows the existing recovery and retry mechanisms to operate.
- The operation does not produce an untracked duplicate deployment.
- Any uncertain external outcome is reconciled before another action is attempted.

The test must distinguish termination before an external action from termination after an external action may already have completed.

### 9.3 Ingress termination

Terminate ingress during route reconciliation.

Verify that:

- The process exits.
- Durable route state remains recoverable.
- Caddy configuration is inspected after restart.
- The controller converges to the latest desired route generation.
- An uncertain mutation does not produce an unsafe blind replay.
- Preview-address state is not advanced without verified active configuration.

### 9.4 Caddy unavailability

Make the Caddy administration service unavailable during reconciliation.

Verify that:

- Ingress does not record an unverified route activation or removal.
- The route remains eligible for recovery.
- The controller resumes after Caddy becomes available.
- Active configuration is read back before convergence is recorded.

### 9.5 PostgreSQL unavailability

Interrupt database access while processes are running.

Verify that:

- Processes do not falsely report durable operations as completed.
- Database errors are surfaced through the existing process error contract.
- Processes recover or return operational errors according to their defined behavior.
- Reconnection does not create duplicate or inconsistent operations.

### 9.6 Shutdown and cancellation

Send SIGTERM to each process.

Verify that:

- The process receives cancellation.
- Active work follows its documented cancellation and recovery behavior.
- Database connections and external clients are released.
- The process exits within its defined shutdown bound.
- No child process is left running unintentionally.

The existing shutdown timeout must be treated as a real acceptance boundary.

## 10. Failure Injection and Determinism

Failure tests must be repeatable.

The orchestrator must control the point at which a process is terminated or a dependency becomes unavailable.

It must avoid relying on arbitrary timing assumptions.

Where an external operation has an uncertain outcome, the test must establish whether the action completed by inspecting the authoritative external state.

A timeout is not proof that an operation did not complete.

The harness must preserve the distinction between:

- Desired database state.
- Observed database state.
- Actual BuildKit artifact state.
- Actual Podman runtime state.
- Actual Caddy active configuration.

Test assertions must use the appropriate source of truth for each claim.

## 11. Cleanup and Resource Ownership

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

Cleanup must run even when:

- An assertion fails.
- A child process exits unexpectedly.
- A dependency fails to start.
- The test times out.
- A restart scenario fails.

Cleanup must not terminate unrelated runner processes or delete unrelated Podman resources.

The harness must identify resources by test-owned names or isolated directories rather than broad system-wide cleanup commands.

The test must report cleanup failures separately from the original test failure.

## 12. Security Requirements

The integration environment is disposable and must not weaken production boundaries.

The following are prohibited:

- Disabling Git TLS verification.
- Weakening production repository URL validation.
- Enabling file-protocol Git checkout in production.
- Exposing the Caddy administration API on a public interface.
- Giving the worker Caddy administration access.
- Giving application containers access to host administrative sockets.
- Publishing application ports on public host interfaces.
- Using privileged application containers as a workaround for rootless runtime failures.
- Using BuildKit's `--oci-worker-no-process-sandbox` as a workaround.
- Disabling system-wide AppArmor user namespace restrictions without a separate security decision.
- Reusing production credentials or certificates.
- Treating the disposable CI runner's security configuration as a production deployment recommendation.

The current RootlessKit-specific AppArmor exception is limited to the disposable CI feasibility environment. Its `unconfined` profile semantics must not be represented as a restrictive sandbox.

Any changes to the test runner's security policy must be documented and reviewed independently.

## 13. CI Workflow Boundaries

The multi-process integration harness must initially run in a dedicated workflow.

The existing main NEXVARIN validation workflow must remain independently useful and must not become dependent on a long-running multi-process test during initial development.

The dedicated workflow must:

- Run on a supported Linux runner.
- Pin external binary versions.
- Verify downloaded release artifacts.
- Resolve Go dependencies before running integration tests.
- Use isolated temporary resources.
- Run the complete integration test with an explicit opt-in environment variable.
- Preserve logs and relevant failure diagnostics.
- Enforce a bounded overall timeout.
- Clean up all resources through unconditional cleanup steps.

The harness must not silently skip required acceptance tests and report success.

A skipped test must be distinguishable from a passed test.

## 14. Acceptance Matrix

| ID | Acceptance requirement | Required evidence |
|---|---|---|
| MP-01 | All three processes start | Actual child process identities and readiness checks |
| MP-02 | API persists an authorized operation | API response and durable database record |
| MP-03 | Worker retrieves exact source revision | Checkout result and immutable commit verification |
| MP-04 | BuildKit produces OCI artifact | Artifact validation and digest |
| MP-05 | Podman deploys the BuildKit artifact | Runtime inspection and deployment record |
| MP-06 | Application becomes ready | Actual health-check result |
| MP-07 | Ingress activates the route | Caddy active-configuration read-back |
| MP-08 | Preview request reaches application | HTTP request through Caddy and expected response |
| MP-09 | API restart is recoverable | Successful request after restart |
| MP-10 | Worker restart is recoverable | Durable operation convergence |
| MP-11 | Ingress restart is recoverable | Route convergence against actual Caddy state |
| MP-12 | Caddy outage is recoverable | Verified route activation after restoration |
| MP-13 | Database outage is handled safely | No false durable success or duplicate operation |
| MP-14 | SIGTERM is bounded | Process exit and resource release |
| MP-15 | Cleanup is complete | No test-owned orphan processes or resources |
| MP-16 | Security boundaries remain intact | Socket, listener, network and privilege inspection |

The complete integration test is accepted only when all mandatory acceptance criteria pass.

## 15. Implementation Sequence

Implementation must proceed through independently reviewable increments.

1. Verify the exact process startup and shutdown interfaces.
2. Verify the Git HTTPS fixture server implementation and worker-specific certificate trust mechanism.
3. Implement the isolated HTTPS Git fixture.
4. Implement the test orchestrator and resource ownership model.
5. Prove independent API, worker and ingress startup and shutdown.
6. Prove API-to-worker operation execution.
7. Prove BuildKit artifact-to-Podman deployment.
8. Prove ingress activation and a real HTTP request through Caddy.
9. Add process restart and dependency failure scenarios.
10. Complete security and cleanup verification.
11. Record the final acceptance evidence.

Each change must be inspected against the current repository before implementation.

Production changes require separate justification and review.

## 16. Explicit Non-Goals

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

## 17. Open Questions

The following must be resolved before implementation:

1. Which HTTPS Git server mechanism can expose `git http-backend` safely on loopback port 443 without introducing unnecessary dependencies?
2. Can the worker's Git subprocess receive a process-scoped CA trust configuration without modifying global runner trust?
3. What exact API authentication and request sequence creates the operation and associated deployment using existing production contracts?
4. Which existing fixture helpers can be reused without bypassing the actual process boundary?
5. How will the orchestrator distinguish process liveness from readiness for each process?
6. How will the test identify and remove only resources created by its own Podman and Caddy instances?
7. Which failure-injection points can be made deterministic without adding test-only production behavior?

These questions must be answered through source inspection and focused experiments before the corresponding implementation begins.

## 18. Governing Principle

The harness must test NEXVARIN as an operating system of cooperating processes, not as a collection of isolated Go functions.

A capability is accepted only when its behavior is observable through the appropriate real interface, its durable state is correct, its failure behavior is recoverable, and its resource boundaries remain intact.

The objective is evidence of a working end-to-end lifecycle—not a green workflow produced by bypassing the system being tested.
