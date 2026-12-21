package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"time"
)

type RouteObservation struct {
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
type Deployment struct {
	ID              string            `json:"id"`
	ProjectID       string            `json:"projectId"`
	RepositoryID    string            `json:"repositoryId"`
	ArtifactID      *string           `json:"artifactId"`
	LastOperationID *string           `json:"lastOperationId"`
	Environment     string            `json:"environment"`
	DesiredState    string            `json:"desiredState"`
	ObservedState   string            `json:"observedState"`
	CreatedAt       time.Time         `json:"createdAt"`
	UpdatedAt       time.Time         `json:"updatedAt"`
	DeletedAt       *time.Time        `json:"deletedAt"`
	Route           *RouteObservation `json:"route"`
}

var generationPattern = regexp.MustCompile(`^[1-9][0-9]{0,18}$`)
var hostnamePattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)+$`)

func oneOf(s string, allowed ...string) bool {
	for _, v := range allowed {
		if s == v {
			return true
		}
	}
	return false
}
func validDeployment(d *Deployment, s Scope) bool {
	if !s.matches(d.ProjectID, d.RepositoryID) || !uuidPattern.MatchString(d.ID) || d.Environment != "preview" || d.CreatedAt.IsZero() || d.UpdatedAt.IsZero() || !oneOf(d.DesiredState, "active", "inactive", "deleted") || !oneOf(d.ObservedState, "unknown", "pending", "deploying", "ready", "failed", "stopping", "stopped", "deleting", "deleted", "needs_reconciliation") {
		return false
	}
	for _, id := range []*string{d.ArtifactID, d.LastOperationID} {
		if id != nil && !uuidPattern.MatchString(*id) {
			return false
		}
	}
	if r := d.Route; r != nil {
		if !uuidPattern.MatchString(r.ID) || len(r.Hostname) > 253 || !hostnamePattern.MatchString(r.Hostname) || !oneOf(r.DesiredState, "active", "inactive") || !oneOf(r.ObservedState, "pending", "active", "removing", "removed", "needs_reconciliation") || !generationPattern.MatchString(r.DesiredGeneration) || (r.ObservedGeneration != nil && !generationPattern.MatchString(*r.ObservedGeneration)) {
			return false
		}
		if r.LastErrorCode != nil && !oneOf(*r.LastErrorCode, "caddy_route_invalid", "caddy_config_conflict", "caddy_unavailable", "caddy_config_anchor_invalid", "caddy_route_identity_conflict", "caddy_route_hostname_conflict", "caddy_route_verification_mismatch", "stale_generation", "route_activation_ineligible", "upstream_changed", "route_missing", "outcome_persist_failed", "unknown") {
			unknown := "unknown"
			r.LastErrorCode = &unknown
		}
		r.LinkEligible = false // independently deny until trusted HTTPS policy exists
	}
	return true
}
func (e *Engine) artifact(ctx context.Context, id string) (Artifact, error) {
	var a Artifact
	if !uuidPattern.MatchString(id) {
		return a, errOutOfScope
	}
	data, status, _, err := e.request(ctx, http.MethodGet, e.repositoryPath()+"/artifacts/"+id, nil, "", true)
	if err != nil {
		return a, err
	}
	if status != 200 || json.Unmarshal(data, &a) != nil || !validArtifact(a, e.scope) || a.ID != id {
		return Artifact{}, errEngineResponse
	}
	return a, nil
}
func (e *Engine) deployments(ctx context.Context, limit int, cursor string, operationID string) (Page[Deployment], error) {
	var p Page[Deployment]
	query := pageQuery(limit, cursor)
	if operationID != "" {
		query += "&operationId=" + url.QueryEscape(operationID)
	}
	data, status, _, err := e.request(ctx, http.MethodGet, e.repositoryPath()+"/deployments"+query, nil, "", true)
	if err != nil {
		return p, err
	}
	if status != 200 || json.Unmarshal(data, &p) != nil || p.Items == nil || len(p.Items) > limit || !validCursor(p.NextCursor) {
		return Page[Deployment]{}, errEngineResponse
	}
	seen := map[string]bool{}
	for i := range p.Items {
		d := &p.Items[i]
		if !validDeployment(d, e.scope) || seen[d.ID] || (operationID != "" && (d.LastOperationID == nil || *d.LastOperationID != operationID)) {
			return Page[Deployment]{}, errEngineResponse
		}
		seen[d.ID] = true
	}
	return p, nil
}
func (e *Engine) deployment(ctx context.Context, id string) (Deployment, error) {
	var d Deployment
	if !uuidPattern.MatchString(id) {
		return d, errOutOfScope
	}
	data, status, _, err := e.request(ctx, http.MethodGet, e.repositoryPath()+"/deployments/"+id, nil, "", true)
	if err != nil {
		return d, err
	}
	if status != 200 || json.Unmarshal(data, &d) != nil || !validDeployment(&d, e.scope) || d.ID != id {
		return Deployment{}, errEngineResponse
	}
	return d, nil
}
func (a *app) deploymentList(w http.ResponseWriter, r *http.Request) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		problem(w, 422, "invalid_request", "Invalid page parameters")
		return
	}
	op := q.Get("operationId")
	if q.Has("operationId") && (len(q["operationId"]) != 1 || !uuidPattern.MatchString(op)) {
		problem(w, 422, "invalid_request", "Invalid operation")
		return
	}
	q.Del("operationId")
	clone := r.Clone(r.Context())
	clone.URL.RawQuery = q.Encode()
	limit, cursor, err := parsePage(clone)
	if err != nil {
		problem(w, 422, "invalid_request", "Invalid page parameters")
		return
	}
	out, err := a.engine.deployments(r.Context(), limit, cursor, op)
	if err != nil {
		engineError(w, err)
		return
	}
	writeJSON(w, 200, out)
}
func (a *app) deploymentDetail(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" {
		problem(w, 422, "invalid_request", "Invalid query")
		return
	}
	out, err := a.engine.deployment(r.Context(), r.PathValue("id"))
	if err != nil {
		engineError(w, err)
		return
	}
	writeJSON(w, 200, out)
}
func (a *app) artifactDetail(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" {
		problem(w, 422, "invalid_request", "Invalid query")
		return
	}
	out, err := a.engine.artifact(r.Context(), r.PathValue("id"))
	if err != nil {
		engineError(w, err)
		return
	}
	writeJSON(w, 200, out)
}
