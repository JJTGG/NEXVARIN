package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type routeRead struct {
	ID                 string     `json:"id"`
	Hostname           string     `json:"hostname"`
	DesiredState       string     `json:"desiredState"`
	ObservedState      string     `json:"observedState"`
	DesiredGeneration  string     `json:"desiredGeneration"`
	ObservedGeneration *string    `json:"observedGeneration"`
	LastReconciledAt   *time.Time `json:"lastReconciledAt"`
	LastErrorCode      *string    `json:"lastErrorCode"`
	LinkEligible       bool       `json:"linkEligible"`
}
type deploymentRead struct {
	ID              string     `json:"id"`
	ProjectID       string     `json:"projectId"`
	RepositoryID    string     `json:"repositoryId"`
	ArtifactID      *string    `json:"artifactId"`
	LastOperationID *string    `json:"lastOperationId"`
	Environment     string     `json:"environment"`
	DesiredState    string     `json:"desiredState"`
	ObservedState   string     `json:"observedState"`
	CreatedAt       time.Time  `json:"createdAt"`
	UpdatedAt       time.Time  `json:"updatedAt"`
	DeletedAt       *time.Time `json:"deletedAt"`
	Route           *routeRead `json:"route"`
}
type deploymentReadPage struct {
	Items      []deploymentRead `json:"items"`
	NextCursor *string          `json:"nextCursor"`
}
type deploymentReadCursor struct {
	Project, Repository, Operation, ID string
	CreatedAt                          time.Time
}

func encodeDeploymentReadCursor(c deploymentReadCursor) string {
	b, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(b)
}
func decodeDeploymentReadCursor(s, p, r, op string) (deploymentReadCursor, error) {
	var c deploymentReadCursor
	if len(s) > 1024 {
		return c, errArtifactListInvalidCursor
	}
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil || json.Unmarshal(b, &c) != nil || c.Project != p || c.Repository != r || c.Operation != op || c.CreatedAt.IsZero() || c.CreatedAt.Year() > 9999 || c.CreatedAt.Year() < 1 {
		return c, errArtifactListInvalidCursor
	}
	if normalized, err := normalizeOperationUUID(c.ID); err != nil || normalized != c.ID {
		return c, errArtifactListInvalidCursor
	}
	return c, nil
}
func safeRouteError(v *string) *string {
	if v == nil {
		return nil
	}
	switch *v {
	case "caddy_route_invalid", "caddy_config_conflict", "caddy_unavailable", "caddy_config_anchor_invalid", "caddy_route_identity_conflict", "caddy_route_hostname_conflict", "caddy_route_verification_mismatch", "stale_generation", "route_activation_ineligible", "upstream_changed", "route_missing", "outcome_persist_failed":
		return v
	default:
		unknown := "unknown"
		return &unknown
	}
}

// A single read-only repeatable-read transaction binds ownership and repository
// availability to the resource snapshot. No runtime inspection or raw metadata.
// Links deliberately remain disabled until trusted HTTPS policy is implemented.
func repositoryReadHandler(pool *pgxpool.Pool, auth operationHTTPAuthenticator, kind string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fail := func(status int, code string) { writeOperationProblem(w, status, http.StatusText(status), code, "") }
		if pool == nil || auth == nil {
			fail(503, "read_unavailable")
			return
		}
		token, ok := bearerTokenFromRequest(r)
		if !ok {
			w.Header().Set("WWW-Authenticate", `Bearer realm="nexvarin"`)
			fail(401, "unauthorized")
			return
		}
		principal, err := auth.Authenticate(r.Context(), token)
		if errors.Is(err, errOperationUnauthenticated) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="nexvarin"`)
			fail(401, "unauthorized")
			return
		}
		if err != nil || !validOperationSubject(principal.Subject) {
			fail(503, "authentication_unavailable")
			return
		}
		p, e1 := normalizeOperationUUID(r.PathValue("projectId"))
		repo, e2 := normalizeOperationUUID(r.PathValue("repositoryId"))
		if e1 != nil || e2 != nil {
			fail(422, "invalid_scope")
			return
		}
		id := ""
		if kind != "deployments" {
			id, err = normalizeOperationUUID(r.PathValue("id"))
			if err != nil {
				fail(422, "invalid_id")
				return
			}
		}
		q, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil {
			fail(422, "invalid_query")
			return
		}
		limit := 20
		var cursor deploymentReadCursor
		op := ""
		if kind != "deployments" && len(q) != 0 {
			fail(422, "invalid_query")
			return
		}
		for key, v := range q {
			if len(v) != 1 || v[0] == "" {
				fail(422, "invalid_query")
				return
			}
			switch key {
			case "limit":
				limit, err = strconv.Atoi(v[0])
				if err != nil || limit < 1 || limit > 100 {
					fail(422, "invalid_limit")
					return
				}
			case "operationId":
				op, err = normalizeOperationUUID(v[0])
				if err != nil {
					fail(422, "invalid_operation_id")
					return
				}
			case "cursor":
			default:
				fail(422, "invalid_query")
				return
			}
		}
		if q.Has("cursor") {
			cursor, err = decodeDeploymentReadCursor(q.Get("cursor"), p, repo, op)
			if err != nil {
				fail(422, "invalid_cursor")
				return
			}
		}
		ctx := r.Context()
		tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			fail(503, "read_unavailable")
			return
		}
		defer tx.Rollback(ctx)
		var authorized int
		err = tx.QueryRow(ctx, `SELECT 1 FROM projects p JOIN repositories r ON r.project_id=p.id WHERE p.id=$1::uuid AND r.id=$2::uuid AND p.owner_subject=$3 AND p.status='active' AND r.is_active`, p, repo, principal.Subject).Scan(&authorized)
		if errors.Is(err, pgx.ErrNoRows) {
			fail(404, "not_found")
			return
		}
		if err != nil {
			fail(503, "read_unavailable")
			return
		}
		var result any
		if kind == "artifact" {
			var a artifactListItem
			err = tx.QueryRow(ctx, `SELECT id::text,project_id::text,repository_id::text,build_operation_id::text,source_revision,artifact_kind,content_digest,verification_status,verified_at,created_at FROM artifacts WHERE project_id=$1::uuid AND repository_id=$2::uuid AND id=$3::uuid AND verification_status='verified'`, p, repo, id).Scan(&a.ID, &a.ProjectID, &a.RepositoryID, &a.BuildOperationID, &a.SourceRevision, &a.ArtifactKind, &a.ContentDigest, &a.VerificationStatus, &a.VerifiedAt, &a.CreatedAt)
			if errors.Is(err, pgx.ErrNoRows) {
				fail(404, "not_found")
				return
			}
			if err != nil {
				fail(503, "read_unavailable")
				return
			}
			result = a
		} else {
			var anchorTime *time.Time
			var anchorID *string
			var exactID *string
			var operationID *string
			if cursor.ID != "" {
				anchorTime = &cursor.CreatedAt
				anchorID = &cursor.ID
			}
			if id != "" {
				exactID = &id
			}
			if op != "" {
				operationID = &op
			}
			rows, err := tx.Query(ctx, `SELECT d.id::text,d.project_id::text,d.repository_id::text,d.artifact_id::text,d.last_operation_id::text,d.environment,d.desired_state,d.observed_state,d.created_at,d.updated_at,d.deleted_at,
 r.id::text,r.hostname,r.desired_state,r.observed_state,r.desired_generation::text,r.observed_generation::text,r.last_reconciled_at,r.last_error_code
 FROM deployments d LEFT JOIN deployment_routes r ON r.deployment_id=d.id AND r.project_id=d.project_id AND r.repository_id=d.repository_id
 WHERE d.project_id=$1::uuid AND d.repository_id=$2::uuid AND ($3::uuid IS NULL OR d.id=$3) AND ($4::uuid IS NULL OR d.last_operation_id=$4)
 AND ($5::timestamptz IS NULL OR (d.created_at,d.id)<($5,$6::uuid))
 ORDER BY d.created_at DESC,d.id DESC LIMIT $7`, p, repo, exactID, operationID, anchorTime, anchorID, limit+1)
			if err != nil {
				fail(503, "read_unavailable")
				return
			}
			page := deploymentReadPage{Items: make([]deploymentRead, 0)}
			for rows.Next() {
				var d deploymentRead
				var rid, host, desired, observed, gen *string
				var route routeRead
				if err = rows.Scan(&d.ID, &d.ProjectID, &d.RepositoryID, &d.ArtifactID, &d.LastOperationID, &d.Environment, &d.DesiredState, &d.ObservedState, &d.CreatedAt, &d.UpdatedAt, &d.DeletedAt, &rid, &host, &desired, &observed, &gen, &route.ObservedGeneration, &route.LastReconciledAt, &route.LastErrorCode); err != nil {
					break
				}
				if rid != nil {
					if host == nil || desired == nil || observed == nil || gen == nil {
						err = errors.New("invalid route")
						break
					}
					route.ID = *rid
					route.Hostname = *host
					route.DesiredState = *desired
					route.ObservedState = *observed
					route.DesiredGeneration = *gen
					route.LastErrorCode = safeRouteError(route.LastErrorCode)
					d.Route = &route
				}
				page.Items = append(page.Items, d)
			}
			rows.Close()
			if err != nil || rows.Err() != nil {
				fail(503, "read_unavailable")
				return
			}
			if kind == "deployment" {
				if len(page.Items) != 1 {
					fail(404, "not_found")
					return
				}
				result = page.Items[0]
			} else {
				if len(page.Items) > limit {
					page.Items = page.Items[:limit]
					last := page.Items[limit-1]
					next := encodeDeploymentReadCursor(deploymentReadCursor{p, repo, op, last.ID, last.CreatedAt})
					page.NextCursor = &next
				}
				result = page
			}
		}
		if err = tx.Commit(ctx); err != nil {
			fail(503, "read_unavailable")
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(result)
	})
}
