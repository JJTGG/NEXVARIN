# NEXVARIN

**Independent infrastructure. Shared foundations. Self-managed operations.**

NEXVARIN is an independent infrastructure engineering project under the TGG HUB ecosystem.

Its mission is to design, build, and operate interoperable infrastructure systems that provide greater ownership, control, reliability, and operational autonomy.

NEXVARIN aims to reduce unnecessary dependence on external infrastructure platforms while progressively developing the ability to manage, maintain, monitor, and recover its own systems wherever technically and economically practical.

> Build infrastructure we can understand, control, verify, and progressively teach to manage itself.

## Engineering status

**Development software — production readiness is not established.** NEXVARIN's initial Engine is a constrained build-to-preview-deployment system. The public default branch is the initial Engine foundation; the [Console integration branch](https://github.com/JJTGG/NEXVARIN/tree/console/connector) contains later controlled Engine acceptance work and a separate development Console.

| Area | Evidence and boundary |
| --- | --- |
| Engine foundation | Go control API, worker, ingress processes and durable PostgreSQL state; default-branch validation passed on `6b0fca6cb97f`. |
| Build and deploy | Controlled HTTPS Git checkout, BuildKit OCI archive, rootless Podman and Caddy preview path passed a disposable Linux CI acceptance run on `console/workflows`. |
| Console | Separate Go server with embedded React/TypeScript UI; development-only, trusted loopback, configured repository, authenticated build/deploy submissions through the Engine API. |
| Console validation | Browser fixtures and actual Engine API with disposable PostgreSQL tested on `13fda29061ab`. Seeded fixture records do not demonstrate real workloads. |
| Operational readiness | Persistent-host restarts/reboot, backup restoration, supervision, storage integrity, production security and other release gates remain separate. |

The Console is **not** a production operator portal. Do not expose or deploy it publicly. Production authentication, restricted ingress, and host connector/profile acceptance remain outstanding. A green workflow does not establish complete operational acceptance.

### Verified workflow evidence

- [Engine validation](https://github.com/JJTGG/NEXVARIN/actions/runs/49394126598) — `main`, `6b0fca6cb97f`, December 14, 2026.
- [Real Engine build-to-preview acceptance](https://github.com/JJTGG/NEXVARIN/actions/runs/50877497816) — `console/workflows`, `2040b3fd19f7`, successful real HTTPS Git, BuildKit, API-driven OCI deployment, API restart/durable recovery, and Caddy preview job. This is evidence for that revision, not a new acceptance run against `console/connector`.
- [Console workflow validation](https://github.com/JJTGG/NEXVARIN/actions/runs/51021454636) — `console/connector`, `13fda29061ab`, December 22, 2026. The workflow ran frontend validation, Go tests/vet/build, browser fixtures, host connector fixture tests, and real Engine API/PostgreSQL browser tests with durable submissions.

## Initial Engine architecture

```mermaid
flowchart LR
    Client["Authorized operator or client"]
    API["Engine API · Go"]
    DB[("PostgreSQL durable state")]
    Worker["Operation worker · Go"]
    Ingress["Ingress controller · Go"]
    Git["Registered HTTPS Git source"]
    BuildKit["BuildKit"]
    OCI["Verified OCI archive"]
    Podman["Rootless Podman"]
    App["Loopback application"]
    Caddy["Caddy preview router"]
    Preview["Controlled preview request"]
    Client --> API
    API <--> DB
    Worker <--> DB
    Ingress <--> DB
    Worker --> Git
    Worker --> BuildKit
    BuildKit --> OCI
    Worker --> Podman
    OCI --> Podman
    Podman --> App
    Ingress --> Caddy
    Preview --> Caddy --> App
```

This is the controlled initial Engine topology from the public design and integration contract. It is not a multi-tenant production architecture. PostgreSQL coordinates durable desired state; the worker executes builds/deployments; ingress independently reconciles Caddy routing. Application traffic is constrained to the verified loopback upstream. The development Console accesses the Engine through its authorized REST API rather than a separate state database.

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

## Implementation and acceptance references

- [OpenAPI contract on main](https://github.com/JJTGG/NEXVARIN/blob/main/api/openapi.yaml)
- [Multi-process integration contract](https://github.com/JJTGG/NEXVARIN/blob/console/connector/docs/testing/multiprocess-integration-contract.md) — describes the controlled lifecycle and test topology; its document status is proposed.
- [Isolated engine operational runbook](https://github.com/JJTGG/NEXVARIN/blob/console/connector/docs/operations/engine.md) — preparation, startup, supervision, recovery and separate release evidence.
- [Development Console README](https://github.com/JJTGG/NEXVARIN/blob/console/connector/console/README.md) — supported workflows, local-only operator setup, build prerequisites and acceptance tests.

### Local source checks

The default branch declares Go 1.27 and toolchain Go 1.27.2 in `go.mod`. On a disposable development checkout:

```bash
git clone https://github.com/JJTGG/NEXVARIN.git
cd NEXVARIN
go test ./...
go vet ./...
```

These source and unit checks do not run or prove the full Engine lifecycle. The integration workflows require isolated PostgreSQL, rootless BuildKit and Podman, Caddy, and a controlled HTTPS Git fixture. Follow the runbook on the relevant development branch; do not use live hosts or credentials for acceptance tests.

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

## Current priorities

1. Repeat and record the controlled end-to-end build, deploy and route acceptance on the relevant exact revision.
2. Demonstrate persistent-host startup, bounded supervision, restart/reboot behaviour, storage integrity and verified backup restoration.
3. Validate remaining Engine reconciliation, cleanup and failure-recovery scenarios; distinguish accepted test evidence from operational guarantees.
4. Complete the development Console's host-connector/profile and access-boundary acceptance, before production exposure.
5. Document explicit operational prerequisites and acceptance gates before expanding scope or declaring any release production-ready.

## Licensing and Contributions

The project license and contribution policy have not yet been established.

Until a license is added, no open-source reuse permission should be assumed.

## Governing Principle

NEXVARIN seeks to build infrastructure that its operators can understand, control, verify, improve, and progressively teach to manage itself responsibly.

It will prioritize explicit boundaries, recoverability, security, and sustainable operation over premature complexity or unsupported claims.
