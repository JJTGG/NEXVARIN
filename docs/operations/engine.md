# Operating the initial engine on an isolated Linux host

Use a dedicated test machine with trusted fixture code. Keep the API and preview listener on loopback. Public hosting, hostile multi-tenancy and automatic resolution of ambiguous or missing runtime instances remain outside the supported operating envelope.

## Prepare

1. Start from a clean checkout. Use the Go toolchain specified in go.mod. In a disposable checkout run `go mod tidy`, review module changes, then run `go build -o ./nexvarin .` and `go vet ./...`. Retain the resolved module files and commit identity with the binary.
2. Provision a new disposable PostgreSQL database. Set DATABASE_URL through the service environment. Run the following once on an empty database using a migration role. Stop on any error. For an existing database, verify migration history and a restorable backup before applying only missing migrations.

```bash
set -euo pipefail
for migration in db/migrations/*.sql; do
  psql "$DATABASE_URL" --no-psqlrc --set=ON_ERROR_STOP=1 --single-transaction --file="$migration"
done
```

3. Use a separate unprivileged worker account. Verify `podman info --format '{{.Host.Security.Rootless}}'` reports true, and `buildctl --addr "$NEXVARIN_BUILDKIT_ADDRESS" debug workers` lists an OCI worker. Use a private rootless BuildKit socket and a durable private artifact directory with mode 0700. Keep process sandboxing enabled.
4. Configure Caddy with a private Unix admin socket accessible to ingress. The reference shape is caddyAdminIntegrationConfig in caddy_admin_integration_test.go. The HTTP server named nexvarin needs a wildcard preview hostname matcher containing a subroute with ID nexvarin-preview-route-namespace and an initially empty routes array. Keep unrelated routes outside this namespace. Verify the loaded configuration before starting ingress.
5. Use the controlled fixture for acceptance. An empty database has no authorized project or repository. Do not insert successful operations, artifacts or route records by hand.

## Start and supervise

Run the same binary as three separate services with distinct environment files. Supply DATABASE_URL to each process. Keep credentials out of logs and command histories. Use separate OS permissions for the worker, ingress and API.

| NEXVARIN_PROCESS | Additional variables |
|---|---|
| api | NEXVARIN_LISTEN_ADDR=127.0.0.1:8080, NEXVARIN_API_TOKEN, NEXVARIN_API_SUBJECT |
| worker | NEXVARIN_WORKER_ID, NEXVARIN_BUILDKIT_PATH (buildctl), NEXVARIN_BUILDKIT_ADDRESS, NEXVARIN_ARTIFACT_DIRECTORY, NEXVARIN_PODMAN_PATH, optional NEXVARIN_GIT_CA_FILE |
| ingress | NEXVARIN_INGRESS_WORKER_ID, NEXVARIN_CADDY_ADMIN_SOCKET, NEXVARIN_CADDY_SERVER_NAME, NEXVARIN_PREVIEW_SUFFIX |

Start the API first. Check both `curl -fsS http://127.0.0.1:8080/health/live` and `curl -fsS http://127.0.0.1:8080/health/ready`. Start worker and ingress next. Confirm a controlled operation completes and a preview returns the expected body with its assigned Host header. Startup logs alone cannot establish readiness.

Configure the host supervisor to restart failed processes with bounded backoff and alert on repeated failures. Stop submissions before planned maintenance. Drain running work, send SIGTERM, wait for exit and inspect child processes. Stop supporting services last. A forced exit requires an inventory check.

## Recover

- **PostgreSQL connectivity loss** — Stop writes. Check readiness and connectivity using the same service identity. Restore access, restart exited services and verify the original operation IDs and artifacts. Replay an identical request only with its original idempotency key.
- **Worker loss** — A worker sweeps up to 32 expired leases per poll before claiming work. The default lease is two minutes. An expired running or cancellation request enters needs_reconciliation with an audit event. A pending deployment can already have a running container.
- **Interrupted build** — The worker removes the source checkout and records a pending artifact before publishing by hard link on the same private filesystem. An interrupted registration can recover from one matching pending or verified row. The worker checks the request fingerprint, revision, operation, image reference, private path, archive digest, OCI index and referenced blobs. It promotes a valid pending artifact and records success with history in one transaction. It never reruns BuildKit during inspection. Missing files or invalid evidence stay unresolved. Check the staging and digest directories, operation events and artifact rows before manual intervention. Preserve orphaned files for investigation. A crash before the pending record requires operator review.
- **Uncertain deployment** — Pause new attempts. Match the deployment and operation IDs to the Podman labels io.nexvarin.deployment-id and io.nexvarin.operation-id. Compare the archive digest, image identity, container ID, port binding, application response and actual Caddy route. Preserve evidence if any check disagrees. Do not force a terminal state, delete by name or retry under a fresh key. After fencing the expired lease, the worker inspects at most one due uncertain deploy operation per queue pass. A matching, running container with verified archive/config digest, preserved instance identity, loopback port and HTTP readiness can be adopted atomically with operation success and an audit event, without another attempt. Ingress discovers the ready deployment after success. Absent, stopped, conflicting or non-ready containers remain unresolved; inspections are scheduled again after one minute. Cancellation-related uncertainty requires operator review. No automatic creation, restart, removal or blind retry is performed.
- **Ingress loss** — Restore admin socket access. Allow the lease to expire and check the active route ID, hostname and upstream against the desired generation. Confirm unrelated hostnames cannot reach the application. Active routes become eligible for reinspection after five minutes. Recovery time also depends on controller load. Verify operator-owned routes independently after restoring Caddy.

Use this read-only query for triage. It excludes credentials and lease tokens.

```sql
SELECT o.id, o.status, o.error_code, o.attempt_count, o.lease_expires_at,
       d.id AS deployment_id, d.observed_state, d.runtime_instance_ref,
       d.upstream_address, r.hostname, r.desired_generation, r.observed_generation
FROM operations o
LEFT JOIN deployments d ON d.last_operation_id = o.id
LEFT JOIN deployment_routes r ON r.deployment_id = d.id
WHERE o.status IN ('running', 'cancel_requested', 'needs_reconciliation');
```

## Release evidence

Run both workflows on the same revision. Review each explicit integration PASS and cleanup outcome. Follow the [acceptance matrix](../testing/multiprocess-integration-contract.md). Record host reboot, backup restore, persistent storage and supervisor results separately. CI uses disposable infrastructure with test-only permissions. Never apply its host overrides to a production machine.
