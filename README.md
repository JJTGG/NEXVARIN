# NEXVARIN

**Independent infrastructure. Shared foundations. Self-managed operations.**

NEXVARIN is an independent infrastructure engineering project under the TGG HUB ecosystem.

Its mission is to design, build, and operate interoperable infrastructure systems that provide greater ownership, control, reliability, and operational autonomy.

NEXVARIN aims to reduce unnecessary dependence on external infrastructure platforms while progressively developing the ability to manage, maintain, monitor, and recover its own systems wherever technically and economically practical.

> Build infrastructure we can understand, control, verify, and progressively teach to manage itself.

## Project Status

- **Phase:** Initial engine implementation and integration
- **Project definition:** Q1–Q10 locked
- **Initial build specification:** v0.1 locked
- **Control-plane foundation:** Implemented, with integration and acceptance work ongoing
- **Database layer:** Initial schema and sequential SQL migrations implemented; local PostgreSQL setup and operational bootstrap remain in progress
- **Build and runtime components:** BuildKit and rootless Podman installed and independently smoke-tested in the development environment
- **Deployment and routing:** Deployment execution and durable route-management components implemented; complete end-to-end validation remains outstanding
- **Production readiness:** Not established

NEXVARIN is under active development. Individual components and local smoke tests are not evidence that the complete engine is production-ready. The full API-to-build-to-deployment-to-preview-route lifecycle, operational supervision, and failure-recovery acceptance criteria must be demonstrated before the initial engine can be considered complete.

## Vision

Build an independently operated infrastructure ecosystem whose systems can cooperate through explicit contracts while retaining their own purposes, implementations, and lifecycles.

NEXVARIN aims to progressively provide the capabilities needed to build, deploy, execute, store, secure, observe, maintain, and recover software systems.

Its long-term direction includes bounded autonomous operations, practical dependency independence, and infrastructure that can verify its own state and recover from defined failures.

## Scope

The planned infrastructure domains include:

- **Deployment and builds:** Source integration, isolated build execution, artifact management, releases, and rollback.
- **Compute and networking:** Workload execution, resource scheduling, capacity management, routing, domains, and connectivity.
- **Backend and databases:** Application APIs, database services, identity integration, and data operations.
- **Storage and asynchronous work:** Persistent data, object storage, queues, scheduled jobs, and durable workflows.
- **Identity and security:** Authentication, authorization, workload identity, secrets, tenant isolation, and auditability.
- **Operations and reliability:** Observability, resource reconciliation, backups, restoration, and recovery.
- **Usage and economics:** Resource measurement, usage attribution, quotas, cost reconciliation, and future billing capabilities where appropriate.

These are planned domains, not a declaration that every system will be built immediately.

## Architecture Principles

### 1. Independent Systems

Each system retains a defined purpose, lifecycle, implementation, and set of requirements.

Systems may cooperate without being forced into one tightly coupled product.

### 2. Shared Foundations

Common contracts may support identity, authorization, resource ownership, operation tracking, observability, and usage accounting where sharing provides a demonstrated benefit.

### 3. Operational Autonomy

Systems should progressively learn to detect failures, reconcile state, enforce policies, perform routine maintenance, and recover from supported failure scenarios.

Autonomous actions must remain bounded, authorized, observable, and verifiable.

### 4. Reduced External Dependency

NEXVARIN aims to favor self-hostable components, replaceable provider interfaces, portable data formats, and documented recovery paths where practical.

External dependencies will be identified and managed rather than assumed to disappear completely.

### 5. Security by Design

Least privilege, workload isolation, controlled credentials, explicit network boundaries, and auditable administrative actions must be considered from the beginning.

### 6. Explicit State and Recovery

Resources must have identifiable ownership, lifecycle state, and operation history.

Desired state must be distinguished from observed reality. Uncertain outcomes must be reconciled before being reported as successful.

### 7. Measurable Resource Usage

Observed consumption, internal usage accounting, provider costs, customer-billable usage, and enforceable limits are distinct concepts.

Their relationships must be explicit and auditable.

### 8. Evidence-Driven Engineering

Design decisions must be supported by relevant evidence, explicit requirements, adversarial review, and repeatable tests.

Capabilities must earn claims of reliability, security, portability, and autonomy through demonstrated results.

## Engineering Method

NEXVARIN follows this method:

**Investigate → Extract → Red team → Enhance → Apply**

1. **Investigate:** Examine existing systems, documentation, architecture, interfaces, and evidence.
2. **Extract:** Identify useful mechanisms, limitations, and underlying requirements.
3. **Red team:** Challenge assumptions and examine failure paths, security risks, and unintended consequences.
4. **Enhance:** Develop improvements supported by the findings.
5. **Apply:** Decide what to adopt, adapt, reject, test further, or keep independent.

Further investigation should be triggered by a concrete unresolved question, not by an obligation to research indefinitely.

## Initial Engine

The first implementation target is a controlled build and deployment engine operating against one configured Caddy server.

The initial lifecycle is intended to demonstrate that NEXVARIN can:

1. Accept an authorized source revision from a registered repository.
2. Record a durable operation and its identity.
3. Check out the intended source revision through a controlled HTTPS source fixture.
4. Build the source in a controlled environment.
5. Export and verify an OCI-compatible artifact.
6. Create a separate deployment operation and deploy the verified artifact to a rootless runtime.
7. Verify runtime health and enforce the intended network-binding boundary.
8. Discover and persist the deployment's preview route.
9. Reconcile the route into Caddy and verify that the preview hostname reaches the deployed application.
10. Record outcomes and reconcile incomplete or uncertain operations.

The control plane uses separate API, worker, and ingress processes. PostgreSQL is the durable coordination and state store; external runtime and ingress state must be reconciled against durable records rather than treated as authoritative on their own.

The initial scope is deliberately bounded. Public registration, arbitrary untrusted builds, production multi-tenancy, multi-node scheduling, and support for multiple ingress servers are not part of this first engine acceptance target.

### Implementation Baseline

| Area | Current direction / status |
|---|---|
| Control API and worker processes | Go; implemented, integration acceptance ongoing |
| Durable state | PostgreSQL; schema and sequential SQL migrations implemented |
| API contracts | OpenAPI |
| Build engine | BuildKit; installed and independently smoke-tested |
| Build artifact | OCI-compatible archive; manual BuildKit-to-Podman transfer smoke-tested |
| Initial runtime | Rootless Podman; independently smoke-tested |
| Initial ingress | Caddy with verified loopback preview routing in CI |
| Web console | Planned; not yet established as part of the initial engine |
| Telemetry | OpenTelemetry remains a planned direction |

The disposable Linux acceptance workflow builds from a controlled HTTPS Git repository, verifies the archive digest, deploys through rootless Podman and serves the application through Caddy. See the [engine runbook](docs/operations/engine.md) for startup, supervision, recovery and remaining release checks.

Technology choices may evolve where testing identifies a concrete compatibility, security, or operational reason to change them.

## Acceptance and Reliability

The initial engine will not be considered complete solely because individual packages or components pass unit tests.

Acceptance requires a repeatable end-to-end test in which independently running API, worker, and ingress processes coordinate through PostgreSQL and the real build, runtime, and routing components. The test must verify the complete preview deployment path without manually manufacturing operation, artifact, deployment, or route records.

The acceptance suite must also exercise defined failure and recovery scenarios, including process restarts, worker interruption, ingress reconciliation after restart, unavailable dependencies, uncertain external outcomes, graceful shutdown, and resource cleanup.

Operational readiness additionally requires documented and repeatable configuration, startup, supervision, shutdown, and recovery procedures for the engine processes and their dependencies.

## Relationship with TGG HUB

TGG HUB is the umbrella ecosystem under which NEXVARIN and other independent projects exist.

NEXVARIN has its own identity, architecture, goals, and development lifecycle. Its infrastructure may eventually support other TGG HUB projects and external users.

Projects within TGG HUB remain standalone. Membership in the ecosystem does not automatically make every project dependent on NEXVARIN.

## Five-Year Direction

NEXVARIN aims to become an independently operated infrastructure ecosystem whose systems can:

- Operate through clear and maintainable interfaces.
- Manage resources with traceable ownership and lifecycle state.
- Recover from defined failures through tested procedures.
- Automate routine operations within explicit safety boundaries.
- Explain resource consumption and infrastructure costs.
- Reduce unnecessary dependencies while preserving practical replacement and recovery paths.
- Provide dependable capabilities to independent projects without forcing unnecessary architectural coupling.

Progress will be judged by working capabilities, verified guarantees, operational evidence, and sustainable maintenance—not simply by the number of systems or features created.

## Current Priorities

1. Complete the PostgreSQL operational setup and establish a safe, repeatable database bootstrap and migration procedure.
2. Prove the complete BuildKit-produced OCI artifact handoff into the NEXVARIN deployment executor and rootless Podman runtime.
3. Implement and validate a controlled HTTPS Git source fixture and immutable source checkout path.
4. Build the executable multi-process integration harness for independently running API, worker, and ingress processes.
5. Verify preview-route creation, Caddy reconciliation, and an actual request through the preview hostname to the deployed application.
6. Complete failure, restart, recovery, shutdown, and cleanup acceptance tests.
7. Establish repeatable operational procedures before expanding the engine's scope.

The initial engine scope remains the priority until its acceptance criteria are demonstrated.

## Licensing and Contributions

The project license and contribution policy have not yet been established.

Until a license is added, no open-source reuse permission should be assumed.

## Governing Principle

NEXVARIN seeks to build infrastructure that its operators can understand, control, verify, improve, and progressively teach to manage itself responsibly.

It will prioritize explicit boundaries, recoverability, security, and sustainable operation over premature complexity or unsupported claims.
