package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// This deliberately has no Deploy method. Reconciliation may only observe
// an existing instance; absence alone cannot fence external side effects.
type operationWorkerDeployInspector interface {
	InspectReady(context.Context, operationWorkerDeployRuntimeRequest, string) (operationWorkerDeployRuntimeResult, error)
}

type operationWorkerDeployReconciler struct {
	Pool              *pgxpool.Pool
	ArtifactDirectory string
	Runtime           operationWorkerDeployInspector
}

// ReconcileOnce examines at most one due uncertain deployment. The database
// row lock serializes adoption with other reconcilers and state changes.
// The runtime observation is bounded and never mutates Podman. A process
// crash rolls back the entire decision, leaving the original operation due.
func (reconciler operationWorkerDeployReconciler) ReconcileOnce(ctx context.Context, workerID string) error {
	if reconciler.Pool == nil || reconciler.Runtime == nil {
		return errors.New("deployment reconciliation is not configured")
	}
	ctx, cancel := context.WithTimeout(ctx, 50*time.Second)
	defer cancel()

	tx, err := reconciler.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	var operationID, projectID, repositoryID, fingerprint, sourceRevision, parentID string
	var payload []byte
	err = tx.QueryRow(ctx, `
		SELECT o.id::text, o.project_id::text, o.repository_id::text,
		       o.request_payload::text, o.request_fingerprint,
		       COALESCE(o.source_revision, ''), COALESCE(o.parent_operation_id::text, '')
		FROM operations o
		WHERE o.operation_type = 'deploy'
		  AND o.status = 'needs_reconciliation'
		  AND o.lease_owner IS NULL AND o.lease_expires_at IS NULL
		  AND o.next_attempt_at <= statement_timestamp()
		  AND NOT EXISTS (
		      SELECT 1 FROM operation_events e
		      WHERE e.operation_id = o.id
		        AND (e.from_status = 'cancel_requested' OR e.to_status = 'cancel_requested')
		  )
		ORDER BY o.next_attempt_at, o.id
		LIMIT 1 FOR UPDATE OF o SKIP LOCKED
	`).Scan(&operationID, &projectID, &repositoryID, &payload, &fingerprint, &sourceRevision, &parentID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}

	// Reuse the due timestamp only for inspection scheduling. The normal
	// queue excludes needs_reconciliation, and attempt_count is untouched.
	deferInspection := func() error {
		if _, err := tx.Exec(ctx, `
			UPDATE operations
			SET next_attempt_at = clock_timestamp() + interval '1 minute'
			WHERE id = $1::uuid AND status = 'needs_reconciliation'
		`, operationID); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}

	request, _, computedFingerprint, err := normalizeOperationRequest(payload)
	if err != nil || computedFingerprint != fingerprint ||
		request.OperationType != operationTypeDeploy ||
		request.SourceRevision != sourceRevision ||
		request.ParentOperationID != parentID ||
		request.ApplicationPort < 1 || request.ApplicationPort > maxOperationApplicationPort {
		return deferInspection()
	}

	var deploymentID, storedInstance, state string
	err = tx.QueryRow(ctx, `
		SELECT id::text, COALESCE(runtime_instance_ref, ''), observed_state
		FROM deployments
		WHERE project_id = $1::uuid AND repository_id = $2::uuid
		  AND last_operation_id = $3::uuid AND artifact_id = $4::uuid
		  AND desired_state = 'active' AND deleted_at IS NULL
		  AND observed_state IN ('pending', 'deploying', 'ready', 'needs_reconciliation')
		FOR UPDATE
	`, projectID, repositoryID, operationID, request.ArtifactID).Scan(&deploymentID, &storedInstance, &state)
	if errors.Is(err, pgx.ErrNoRows) {
		return deferInspection()
	}
	if err != nil {
		return err
	}

	// A previously persisted ready observation is not sufficient evidence.
	// If it is no longer verifiable, invalidate the upstream and let the
	// ingress controller reconcile any existing route.
	unresolved := func() error {
		if state == "ready" {
			if _, err := tx.Exec(ctx, `
				UPDATE deployments
				SET observed_state = 'needs_reconciliation', upstream_address = NULL,
				    preview_address = NULL, updated_at = clock_timestamp()
				WHERE id = $1::uuid
			`, deploymentID); err != nil {
				return err
			}
		}
		return deferInspection()
	}

	task := operationWorkerTask{
		Claimed: claimedOperation{
			Operation: operationRecord{
				ID:            operationID,
				ProjectID:     projectID,
				RepositoryID:  repositoryID,
				OperationType: operationTypeDeploy,
			},
		},
		Request: request,
	}
	artifact, err := loadOperationWorkerDeployArtifactFrom(ctx, tx, task)
	if errors.Is(err, errOperationWorkerDeployArtifactUnavailable) ||
		errors.Is(err, errOperationWorkerDeployArtifactIntegrity) {
		return unresolved()
	}
	if err != nil {
		return err
	}
	var archive operationWorkerOCIArchiveMetadata
	path, err := verifyOperationWorkerDeployArtifactFileWithMetadata(reconciler.ArtifactDirectory, artifact, &archive)
	if err != nil || !validOperationWorkerDeployPodmanDigest(archive.ConfigDigest) {
		return unresolved()
	}

	probeCtx, stopProbe := context.WithTimeout(ctx, 30*time.Second)
	result, err := reconciler.Runtime.InspectReady(probeCtx, operationWorkerDeployRuntimeRequest{
		OperationID:     operationID,
		DeploymentID:    deploymentID,
		ArtifactPath:    path,
		ArtifactDigest:  artifact.ContentDigest,
		ImageReference:  artifact.Metadata.ImageReference,
		ApplicationPort: request.ApplicationPort,
	}, archive.ConfigDigest)
	stopProbe()
	if err != nil || !result.ReadinessVerified ||
		!validDeployRuntimeInstanceReference(result.RuntimeInstanceReference) ||
		!validOperationWorkerDeployUpstreamAddress(result.UpstreamAddress) ||
		(storedInstance != "" && storedInstance != result.RuntimeInstanceReference) {
		return unresolved()
	}

	if _, err := tx.Exec(ctx, `
		UPDATE deployments
		SET observed_state = 'ready', runtime_instance_ref = $2,
		    upstream_address = $3, updated_at = clock_timestamp()
		WHERE id = $1::uuid
	`, deploymentID, result.RuntimeInstanceReference, result.UpstreamAddress); err != nil {
		return err
	}
	// Finish the original operation and preserve the original uncertainty
	// in its history. Transaction atomicity prevents a partial adoption.
	tag, err := tx.Exec(ctx, `
		WITH resolved AS (
			UPDATE operations
			SET status = 'succeeded', error_code = NULL, error_summary = NULL,
			    finished_at = clock_timestamp(), updated_at = clock_timestamp()
			WHERE id = $1::uuid AND status = 'needs_reconciliation'
			  AND lease_owner IS NULL AND lease_expires_at IS NULL
			RETURNING project_id, id, attempt_count, max_attempts
		)
		INSERT INTO operation_events
		    (project_id, operation_id, event_type, from_status, to_status, actor_subject, details)
		SELECT project_id, id, 'operation.succeeded', 'needs_reconciliation', 'succeeded', $2,
		       jsonb_build_object('attemptCount', attempt_count, 'maxAttempts', max_attempts,
		                          'reconciled', true, 'evidence', 'verified_running_container')
		FROM resolved
	`, operationID, workerID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("deployment reconciliation lost operation %s", operationID)
	}
	return tx.Commit(ctx)
}

// InspectReady adopts nothing by itself. Verify the immutable image ID from
// the validated OCI config digest, rather than trusting a mutable tag or
// engine labels alone. A stopped, absent or conflicting container is not
// automatically started, recreated or removed.
func (runtime operationWorkerDeployPodmanRuntime) InspectReady(
	ctx context.Context,
	request operationWorkerDeployRuntimeRequest,
	configDigest string,
) (operationWorkerDeployRuntimeResult, error) {
	var empty operationWorkerDeployRuntimeResult
	if ctx == nil || request.ApplicationPort < 1 || !validOperationWorkerDeployPodmanDigest(configDigest) {
		return empty, errors.New("invalid deployment reconciliation input")
	}
	if err := runtime.validateRequest(request); err != nil {
		return empty, err
	}
	if err := runtime.verifyRootless(ctx); err != nil {
		return empty, err
	}
	name := operationWorkerDeployPodmanContainerName(request.DeploymentID)
	container, exists, err := runtime.inspectContainer(ctx, name)
	if err != nil || !exists || !runtime.containerMatches(container, request) ||
		!container.State.Running ||
		strings.TrimPrefix(container.Image, "sha256:") != strings.TrimPrefix(configDigest, "sha256:") {
		return empty, unknownPodmanDeployOutcome("existing container identity or running state could not be verified")
	}
	return runtime.readyResultForContainer(ctx, name, request, container)
}

var _ operationWorkerDeployInspector = operationWorkerDeployPodmanRuntime{}
