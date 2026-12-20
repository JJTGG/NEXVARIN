package main

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Only a unique durable publication record and matching local OCI bytes
// authorize recovery. Never infer ownership from an unregistered file.
func (worker operationWorkerRunner) reconcileBuild(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	tx, err := worker.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	var a operationWorkerDeployArtifact
	var payload, metadata []byte
	var fingerprint, revision, status string
	err = tx.QueryRow(ctx, `
		SELECT o.id::text, o.project_id::text, o.repository_id::text,
		       o.request_payload::text, o.request_fingerprint, o.source_revision,
		       a.id::text, a.source_revision, a.artifact_reference, a.content_digest,
		       a.metadata::text, a.verification_status
		FROM operations o JOIN artifacts a ON a.build_operation_id=o.id
		  AND a.project_id=o.project_id AND a.repository_id=o.repository_id
		WHERE o.operation_type='build' AND o.status='needs_reconciliation'
		  AND o.lease_owner IS NULL AND o.parent_operation_id IS NULL
		  AND o.next_attempt_at<=statement_timestamp() AND o.attempt_count>0
		  AND o.error_code IN ('worker_lease_expired','artifact_publish_uncertain',
		      'artifact_registration_uncertain','worker_cancelled','lease_renewal_failed','outcome_persist_failed')
		  AND a.verification_status IN ('pending','verified') AND a.artifact_kind='oci_image'
		  AND NOT EXISTS (SELECT 1 FROM artifacts other WHERE other.build_operation_id=o.id AND other.id<>a.id)
		  AND NOT EXISTS (SELECT 1 FROM operation_events ev WHERE ev.operation_id=o.id
		      AND (ev.from_status='cancel_requested' OR ev.to_status='cancel_requested'))
		ORDER BY o.next_attempt_at, o.id LIMIT 1 FOR UPDATE OF o,a SKIP LOCKED
	`).Scan(&a.BuildOperationID, &a.ProjectID, &a.RepositoryID, &payload, &fingerprint,
		&revision, &a.ID, &a.SourceRevision, &a.ArtifactReference, &a.ContentDigest, &metadata, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}

	request, _, computed, requestErr := normalizeOperationRequest(payload)
	image, imageErr := operationWorkerBuildImageReference(a.BuildOperationID)
	valid := requestErr == nil && imageErr == nil && request.OperationType == operationTypeBuild &&
		computed == fingerprint && request.SourceRevision == revision && a.SourceRevision == revision &&
		json.Unmarshal(metadata, &a.Metadata) == nil && a.Metadata.BuildOperationID == a.BuildOperationID &&
		a.Metadata.SourceRevision == revision && a.Metadata.ImageReference == image && a.Metadata.SourceProvider != ""
	if valid {
		_, err = verifyOperationWorkerDeployArtifactFile(worker.ArtifactDirectory, a)
		valid = err == nil
	}
	if !valid {
		if _, err := tx.Exec(ctx, `
			UPDATE operations SET next_attempt_at=clock_timestamp()+interval '1 minute'
			WHERE id=$1::uuid
		`, a.BuildOperationID); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}

	if status == "pending" {
		tag, err := tx.Exec(ctx, `
			UPDATE artifacts SET verification_status='verified', verified_at=clock_timestamp()
			WHERE id=$1::uuid AND verification_status='pending'
		`, a.ID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return errOperationOutcomeStateConflict
		}
	}
	tag, err := tx.Exec(ctx, `
		WITH resolved AS (
			UPDATE operations SET status='succeeded', finished_at=clock_timestamp(),
			    updated_at=clock_timestamp(), error_code=NULL, error_summary=NULL
			WHERE id=$1::uuid AND status='needs_reconciliation' AND lease_owner IS NULL
			RETURNING id, project_id, attempt_count, max_attempts
		)
		INSERT INTO operation_events (project_id, operation_id, event_type, from_status,
		                              to_status, actor_subject, details)
		SELECT project_id, id, 'operation.succeeded', 'needs_reconciliation', 'succeeded', $2,
		       jsonb_build_object('reconciled',true,'evidence','verified_oci_archive',
		                          'artifactId',$3::text,'attemptCount',attempt_count,'maxAttempts',max_attempts)
		FROM resolved
	`, a.BuildOperationID, worker.WorkerID, a.ID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errOperationOutcomeStateConflict
	}
	return tx.Commit(ctx)
}
