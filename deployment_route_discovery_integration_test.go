package main

import (
	"context"
	"errors"
	"testing"
	"time"
)

func createDeploymentRouteDiscoveryDeployment(
	t *testing.T,
	fixture *deploymentRouteStoreIntegrationFixture,
) string {
	t.Helper()

	ctx, cancel := context.WithTimeout(
		context.Background(),
		10*time.Second,
	)
	defer cancel()

	var deploymentID string
	err := fixture.pool.QueryRow(ctx, `
		INSERT INTO deployments (
			project_id,
			repository_id,
			created_by_subject
		)
		VALUES ($1::uuid, $2::uuid, $3)
		RETURNING id::text
	`,
		fixture.projectID,
		fixture.repositoryID,
		fixture.requestedBy,
	).Scan(&deploymentID)
	if err != nil {
		t.Fatalf("create deployment discovery fixture: %v", err)
	}

	return deploymentID
}

func markDeploymentRouteDiscoveryDeploymentReady(
	t *testing.T,
	fixture *deploymentRouteStoreIntegrationFixture,
	deploymentID string,
) {
	t.Helper()

	ctx, cancel := context.WithTimeout(
		context.Background(),
		10*time.Second,
	)
	defer cancel()

	const sourceRevision = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	const requestFingerprint = "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	const contentDigest = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

	var buildOperationID string
	err := fixture.pool.QueryRow(ctx, `
		INSERT INTO operations (
			project_id,
			repository_id,
			operation_type,
			status,
			requested_by,
			idempotency_scope,
			idempotency_key,
			request_fingerprint,
			source_revision,
			finished_at
		)
		VALUES (
			$1::uuid,
			$2::uuid,
			'build',
			'succeeded',
			$3,
			'ingress-discovery-test',
			$4,
			$5,
			$6,
			clock_timestamp()
		)
		RETURNING id::text
	`,
		fixture.projectID,
		fixture.repositoryID,
		fixture.requestedBy,
		deploymentID,
		requestFingerprint,
		sourceRevision,
	).Scan(&buildOperationID)
	if err != nil {
		t.Fatalf("create deployment build operation fixture: %v", err)
	}

	var artifactID string
	err = fixture.pool.QueryRow(ctx, `
		INSERT INTO artifacts (
			project_id,
			repository_id,
			build_operation_id,
			source_revision,
			artifact_reference,
			content_digest
		)
		VALUES (
			$1::uuid,
			$2::uuid,
			$3::uuid,
			$4,
			$5,
			$6
		)
		RETURNING id::text
	`,
		fixture.projectID,
		fixture.repositoryID,
		buildOperationID,
		sourceRevision,
		"oci://integration.invalid/"+deploymentID,
		contentDigest,
	).Scan(&artifactID)
	if err != nil {
		t.Fatalf("create deployment artifact fixture: %v", err)
	}

	_, err = fixture.pool.Exec(ctx, `
		UPDATE deployments
		SET
			artifact_id = $2::uuid,
			observed_state = 'ready',
			upstream_address = '127.0.0.1:8080'
		WHERE id = $1::uuid
	`,
		deploymentID,
		artifactID,
	)
	if err != nil {
		t.Fatalf("mark deployment ready: %v", err)
	}
}

func setDeploymentRouteDiscoveryCreatedAt(
	t *testing.T,
	fixture *deploymentRouteStoreIntegrationFixture,
	deploymentID string,
	createdAt time.Time,
) {
	t.Helper()

	ctx, cancel := context.WithTimeout(
		context.Background(),
		10*time.Second,
	)
	defer cancel()

	_, err := fixture.pool.Exec(ctx, `
		UPDATE deployments
		SET created_at = $2
		WHERE id = $1::uuid
	`,
		deploymentID,
		createdAt,
	)
	if err != nil {
		t.Fatalf("set deployment creation time: %v", err)
	}
}

func createDeploymentRouteForDiscoveryTest(
	ctx context.Context,
	fixture *deploymentRouteStoreIntegrationFixture,
	deploymentID string,
) (createDeploymentRouteResult, error) {
	return createDeploymentRoute(
		ctx,
		fixture.pool,
		createDeploymentRouteInput{
			ProjectID:     fixture.projectID,
			RepositoryID:  fixture.repositoryID,
			DeploymentID:  deploymentID,
			PreviewSuffix: "preview.example.test",
		},
	)
}

func TestFindNextDeploymentWithoutRouteIntegrationOrdersEligibleDeployments(
	t *testing.T,
) {
	fixture := newDeploymentRouteStoreIntegrationFixture(t)

	ctx, cancel := context.WithTimeout(
		context.Background(),
		20*time.Second,
	)
	defer cancel()

	deploymentIDs := []string{
		fixture.deploymentID,
		createDeploymentRouteDiscoveryDeployment(t, fixture),
		createDeploymentRouteDiscoveryDeployment(t, fixture),
	}

	for _, deploymentID := range deploymentIDs {
		markDeploymentRouteDiscoveryDeploymentReady(
			t,
			fixture,
			deploymentID,
		)
	}

	oldest := time.Date(
		2026, time.January, 1,
		0, 0, 0, 0,
		time.UTC,
	)
	tied := oldest.Add(time.Hour)

	setDeploymentRouteDiscoveryCreatedAt(
		t,
		fixture,
		deploymentIDs[0],
		oldest,
	)
	setDeploymentRouteDiscoveryCreatedAt(
		t,
		fixture,
		deploymentIDs[1],
		tied,
	)
	setDeploymentRouteDiscoveryCreatedAt(
		t,
		fixture,
		deploymentIDs[2],
		tied,
	)

	first, err := findNextDeploymentWithoutRoute(ctx, fixture.pool)
	if err != nil {
		t.Fatalf("discover oldest eligible deployment: %v", err)
	}

	if first.DeploymentID != deploymentIDs[0] {
		t.Fatalf(
			"first candidate = %q, want oldest deployment %q",
			first.DeploymentID,
			deploymentIDs[0],
		)
	}
	if first.ProjectID != fixture.projectID {
		t.Errorf(
			"candidate project ID = %q, want %q",
			first.ProjectID,
			fixture.projectID,
		)
	}
	if first.RepositoryID != fixture.repositoryID {
		t.Errorf(
			"candidate repository ID = %q, want %q",
			first.RepositoryID,
			fixture.repositoryID,
		)
	}

	if _, err := createDeploymentRouteForDiscoveryTest(
		ctx,
		fixture,
		deploymentIDs[0],
	); err != nil {
		t.Fatalf("create route for oldest deployment: %v", err)
	}

	second, err := findNextDeploymentWithoutRoute(ctx, fixture.pool)
	if err != nil {
		t.Fatalf("discover candidate after oldest route creation: %v", err)
	}

	tieExpected := deploymentIDs[1]
	tieOther := deploymentIDs[2]
	if tieOther < tieExpected {
		tieExpected, tieOther = tieOther, tieExpected
	}

	if second.DeploymentID != tieExpected {
		t.Fatalf(
			"candidate after oldest route creation = %q, want UUID tie-break winner %q",
			second.DeploymentID,
			tieExpected,
		)
	}

	if _, err := createDeploymentRouteForDiscoveryTest(
		ctx,
		fixture,
		tieExpected,
	); err != nil {
		t.Fatalf("create route for UUID tie-break winner: %v", err)
	}

	third, err := findNextDeploymentWithoutRoute(ctx, fixture.pool)
	if err != nil {
		t.Fatalf("discover final deployment without route: %v", err)
	}

	if third.DeploymentID != tieOther {
		t.Errorf(
			"final candidate = %q, want remaining deployment %q",
			third.DeploymentID,
			tieOther,
		)
	}
}

func TestFindNextDeploymentWithoutRouteIntegrationExcludesIneligibleDeployments(
	t *testing.T,
) {
	fixture := newDeploymentRouteStoreIntegrationFixture(t)

	ctx, cancel := context.WithTimeout(
		context.Background(),
		20*time.Second,
	)
	defer cancel()

	validID := fixture.deploymentID
	inactiveID := createDeploymentRouteDiscoveryDeployment(t, fixture)
	unreadyID := createDeploymentRouteDiscoveryDeployment(t, fixture)
	deletedID := createDeploymentRouteDiscoveryDeployment(t, fixture)

	markDeploymentRouteDiscoveryDeploymentReady(t, fixture, validID)
	markDeploymentRouteDiscoveryDeploymentReady(t, fixture, deletedID)

	if _, err := fixture.pool.Exec(ctx, `
		UPDATE deployments
		SET desired_state = 'inactive'
		WHERE id = $1::uuid
	`, inactiveID); err != nil {
		t.Fatalf("make deployment inactive: %v", err)
	}

	if _, err := fixture.pool.Exec(ctx, `
		UPDATE deployments
		SET deleted_at = clock_timestamp()
		WHERE id = $1::uuid
	`, deletedID); err != nil {
		t.Fatalf("mark deployment deleted: %v", err)
	}

	candidate, err := findNextDeploymentWithoutRoute(ctx, fixture.pool)
	if err != nil {
		t.Fatalf("discover eligible deployment: %v", err)
	}

	if candidate.DeploymentID != validID {
		t.Errorf(
			"candidate = %q, want only eligible deployment %q",
			candidate.DeploymentID,
			validID,
		)
	}

	if candidate.DeploymentID == inactiveID ||
		candidate.DeploymentID == unreadyID ||
		candidate.DeploymentID == deletedID {
		t.Fatal("discovery returned an ineligible deployment")
	}

	// Migrations 000004 and 000005 enforce the upstream-address
	// requirement for newly created ready deployments. The discovery
	// query retains its upstream filter as a defensive eligibility check.
}

func TestFindNextDeploymentWithoutRouteIntegrationReturnsNoCandidate(
	t *testing.T,
) {
	fixture := newDeploymentRouteStoreIntegrationFixture(t)

	ctx, cancel := context.WithTimeout(
		context.Background(),
		10*time.Second,
	)
	defer cancel()

	_, err := findNextDeploymentWithoutRoute(ctx, fixture.pool)
	if !errors.Is(err, errDeploymentRouteCandidateNotFound) {
		t.Fatalf(
			"discovery error = %v, want %v",
			err,
			errDeploymentRouteCandidateNotFound,
		)
	}
}

func TestFindNextDeploymentWithoutRouteIntegrationDoesNotReturnExistingRoute(
	t *testing.T,
) {
	fixture := newDeploymentRouteStoreIntegrationFixture(t)

	ctx, cancel := context.WithTimeout(
		context.Background(),
		15*time.Second,
	)
	defer cancel()

	markDeploymentRouteDiscoveryDeploymentReady(
		t,
		fixture,
		fixture.deploymentID,
	)

	if _, err := createDeploymentRouteForDiscoveryTest(
		ctx,
		fixture,
		fixture.deploymentID,
	); err != nil {
		t.Fatalf("create existing deployment route: %v", err)
	}

	_, err := findNextDeploymentWithoutRoute(ctx, fixture.pool)
	if !errors.Is(err, errDeploymentRouteCandidateNotFound) {
		t.Fatalf(
			"discovery with existing route error = %v, want no-candidate",
			err,
		)
	}
}
