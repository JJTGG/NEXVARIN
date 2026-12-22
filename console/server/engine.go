package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const maxEngineResponse = 2 << 20

var errEngineResponse = errors.New("invalid or unavailable Engine response")
var errOutOfScope = errors.New("out of scope")

type engineProblem struct{ status int }

func (p engineProblem) Error() string { return "Engine request rejected" }

type Operation struct {
	ID                string     `json:"id"`
	ProjectID         string     `json:"projectId"`
	RepositoryID      string     `json:"repositoryId"`
	ParentOperationID *string    `json:"parentOperationId,omitempty"`
	OperationType     string     `json:"operationType"`
	Status            string     `json:"status"`
	SourceRevision    *string    `json:"sourceRevision,omitempty"`
	AttemptCount      *int       `json:"attemptCount"`
	MaxAttempts       *int       `json:"maxAttempts"`
	StartedAt         *time.Time `json:"startedAt,omitempty"`
	FinishedAt        *time.Time `json:"finishedAt,omitempty"`
	CreatedAt         time.Time  `json:"createdAt"`
	UpdatedAt         time.Time  `json:"updatedAt"`
	// No raw upstream errorSummary or errorCode: presentation uses generic
	// status explanations until explicit safe code mappings are implemented.
}

type Artifact struct {
	ID                 string    `json:"id"`
	ProjectID          string    `json:"projectId"`
	RepositoryID       string    `json:"repositoryId"`
	BuildOperationID   string    `json:"buildOperationId"`
	SourceRevision     string    `json:"sourceRevision"`
	ArtifactKind       string    `json:"artifactKind"`
	ContentDigest      string    `json:"contentDigest"`
	VerificationStatus string    `json:"verificationStatus"`
	VerifiedAt         time.Time `json:"verifiedAt"`
	CreatedAt          time.Time `json:"createdAt"`
}

type Page[T any] struct {
	Items      []T     `json:"items"`
	NextCursor *string `json:"nextCursor"`
}

type Observation struct {
	State     string    `json:"state"`
	CheckedAt time.Time `json:"checkedAt"`
}
type Connection struct {
	Liveness  Observation `json:"liveness"`
	Readiness Observation `json:"readiness"`
}

type Engine struct {
	origin, token string
	scope         Scope
	client        *http.Client
	calls         chan struct{}
}

func newEngine(cfg config) *Engine {
	e := &Engine{origin: cfg.engineOrigin, token: cfg.engineToken, scope: cfg.scope,
		client: &http.Client{
			Timeout:       6 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			Transport: &http.Transport{
				Proxy:        nil,
				DialContext:  (&net.Dialer{Timeout: 2 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
				MaxIdleConns: 4, MaxConnsPerHost: 4, IdleConnTimeout: 30 * time.Second,
				ResponseHeaderTimeout: 5 * time.Second,
			},
		}, calls: make(chan struct{}, 4),
	}
	if cfg.connectorSocket != "" {
		e.origin = connectorOrigin
		e.token = ""
		t := e.client.Transport.(*http.Transport)
		t.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
			if network != "tcp" || address != "nexvarin-connector.invalid:80" {
				return nil, errEngineResponse
			}
			return (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "unix", cfg.connectorSocket)
		}
	}
	return e
}

func (e *Engine) request(ctx context.Context, method, path string, body []byte, key string, auth bool) ([]byte, int, http.Header, error) {
	select {
	case e.calls <- struct{}{}:
		defer func() { <-e.calls }()
	case <-ctx.Done():
		return nil, 0, nil, errEngineResponse
	default:
		return nil, 0, nil, errEngineResponse
	}
	req, err := http.NewRequestWithContext(ctx, method, e.origin+path, bytes.NewReader(body))
	if err != nil {
		return nil, 0, nil, errEngineResponse
	}
	req.Header.Set("Accept", "application/json")
	if auth && e.token != "" {
		req.Header.Set("Authorization", "Bearer "+e.token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
		req.GetBody = nil
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	resp, err := e.client.Do(req)
	if err != nil {
		return nil, 0, nil, errEngineResponse
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// Never read arbitrary upstream problem details or challenges.
		if path != "/health/ready" || resp.StatusCode != 503 {
			return nil, resp.StatusCode, nil, engineProblem{resp.StatusCode}
		}
	}
	mediaType, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		return nil, resp.StatusCode, nil, errEngineResponse
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxEngineResponse+1))
	if err != nil || len(data) > maxEngineResponse {
		return nil, resp.StatusCode, nil, errEngineResponse
	}
	return data, resp.StatusCode, resp.Header, nil
}

func (e *Engine) observation(ctx context.Context, path string) Observation {
	state := "unknown"
	data, status, _, err := e.request(ctx, http.MethodGet, path, nil, "", false)
	var response struct {
		Status string `json:"status"`
	}
	if err == nil && json.Unmarshal(data, &response) == nil {
		if status == 200 && response.Status == "ok" {
			state = "ok"
		}
		if path == "/health/ready" && status == 503 && response.Status == "unavailable" {
			state = "unavailable"
		}
	}
	return Observation{State: state, CheckedAt: time.Now().UTC()}
}
func (e *Engine) connection(ctx context.Context) Connection {
	// Independent observations and shared deadline, not a composite health claim.
	ctx, cancel := context.WithTimeout(ctx, 7*time.Second)
	defer cancel()
	live := make(chan Observation, 1)
	go func() { live <- e.observation(ctx, "/health/live") }()
	ready := e.observation(ctx, "/health/ready")
	return Connection{Liveness: <-live, Readiness: ready}
}
func (e *Engine) repositoryPath() string {
	return "/v1/projects/" + e.scope.ProjectID + "/repositories/" + e.scope.RepositoryID
}
func pageQuery(limit int, cursor string) string {
	q := url.Values{"limit": {fmt.Sprint(limit)}}
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	return "?" + q.Encode()
}
func validCursor(v *string) bool { return v == nil || (len(*v) > 0 && len(*v) <= 1024) }
func validOperation(op *Operation, s Scope) bool {
	if !s.matches(op.ProjectID, op.RepositoryID) || !uuidPattern.MatchString(op.ID) || op.AttemptCount == nil || op.MaxAttempts == nil ||
		*op.AttemptCount < 0 || *op.MaxAttempts < 1 || *op.AttemptCount > *op.MaxAttempts || op.CreatedAt.IsZero() || op.UpdatedAt.IsZero() || op.Status == "" || op.OperationType == "" {
		return false
	}
	if op.ParentOperationID != nil && !uuidPattern.MatchString(*op.ParentOperationID) {
		return false
	}
	if op.SourceRevision != nil && !revisionPattern.MatchString(*op.SourceRevision) {
		return false
	}
	switch op.Status {
	case "queued", "running", "retry_wait", "cancel_requested", "needs_reconciliation", "succeeded", "failed", "cancelled":
	default:
		op.Status = "unknown"
	}
	switch op.OperationType {
	case "build", "deploy", "cleanup", "reconcile":
	default:
		op.OperationType = "unknown"
	}
	return true
}
func validArtifact(a Artifact, s Scope) bool {
	return s.matches(a.ProjectID, a.RepositoryID) && uuidPattern.MatchString(a.ID) && uuidPattern.MatchString(a.BuildOperationID) &&
		revisionPattern.MatchString(a.SourceRevision) && digestPattern.MatchString(a.ContentDigest) && a.ArtifactKind == "oci_image" &&
		a.VerificationStatus == "verified" && !a.CreatedAt.IsZero() && !a.VerifiedAt.IsZero()
}

func (e *Engine) operations(ctx context.Context, limit int, cursor string) (Page[Operation], error) {
	var out Page[Operation]
	data, status, _, err := e.request(ctx, http.MethodGet, e.repositoryPath()+"/operations"+pageQuery(limit, cursor), nil, "", true)
	if err != nil {
		return out, err
	}
	if status != 200 || json.Unmarshal(data, &out) != nil || out.Items == nil || len(out.Items) > limit || !validCursor(out.NextCursor) {
		return Page[Operation]{}, errEngineResponse
	}
	seen := map[string]bool{}
	for i := range out.Items {
		op := &out.Items[i]
		if !validOperation(op, e.scope) || seen[op.ID] {
			return Page[Operation]{}, errEngineResponse
		}
		seen[op.ID] = true
	}
	return out, nil
}
func (e *Engine) operation(ctx context.Context, id string) (Operation, error) {
	var out Operation
	if !uuidPattern.MatchString(id) {
		return out, errOutOfScope
	}
	data, status, _, err := e.request(ctx, http.MethodGet, "/v1/operations/"+id, nil, "", true)
	if err != nil {
		return out, err
	}
	if status != 200 || json.Unmarshal(data, &out) != nil {
		return Operation{}, errEngineResponse
	}
	if !e.scope.matches(out.ProjectID, out.RepositoryID) {
		return Operation{}, errOutOfScope
	}
	if !validOperation(&out, e.scope) || out.ID != id {
		return Operation{}, errEngineResponse
	}
	return out, nil
}
func (e *Engine) artifacts(ctx context.Context, limit int, cursor string) (Page[Artifact], error) {
	var out Page[Artifact]
	data, status, _, err := e.request(ctx, http.MethodGet, e.repositoryPath()+"/artifacts"+pageQuery(limit, cursor), nil, "", true)
	if err != nil {
		return out, err
	}
	if status != 200 || json.Unmarshal(data, &out) != nil || out.Items == nil || len(out.Items) > limit || !validCursor(out.NextCursor) {
		return Page[Artifact]{}, errEngineResponse
	}
	seen := map[string]bool{}
	for _, a := range out.Items {
		if !validArtifact(a, e.scope) || seen[a.ID] {
			return Page[Artifact]{}, errEngineResponse
		}
		seen[a.ID] = true
	}
	return out, nil
}

// Typed submission contract. Only build and deploy are allowed.
type BuildRequest struct {
	OperationType  string `json:"operationType"`
	SourceRevision string `json:"sourceRevision"`
}
type DeployRequest struct {
	OperationType   string `json:"operationType"`
	ArtifactID      string `json:"artifactId"`
	ApplicationPort int    `json:"applicationPort"`
}
type Submission struct {
	Operation Operation
	Replayed  bool
}

func (e *Engine) submit(ctx context.Context, key string, intent any) (Submission, error) {
	var result Submission
	// Only high-entropy URL-safe keys produced by the future Console workflow.
	if !validSubmissionKey(key) {
		return result, errors.New("invalid idempotency key")
	}
	wantType := ""
	switch v := intent.(type) {
	case BuildRequest:
		if v.OperationType != "build" || !revisionPattern.MatchString(v.SourceRevision) {
			return result, errors.New("invalid build intent")
		}
		wantType = "build"
	case DeployRequest:
		if v.OperationType != "deploy" || !uuidPattern.MatchString(v.ArtifactID) || v.ApplicationPort < 1 || v.ApplicationPort > 65535 {
			return result, errors.New("invalid deploy intent")
		}
		wantType = "deploy"
	default:
		return result, errors.New("unsupported intent")
	}
	body, err := json.Marshal(intent)
	if err != nil {
		return result, err
	}
	data, status, headers, err := e.request(ctx, http.MethodPost, e.repositoryPath()+"/operations", body, key, true)
	if err != nil {
		return result, err
	}
	values := headers.Values("Idempotency-Replayed")
	if len(values) != 1 || !((status == 202 && values[0] == "false") || (status == 200 && values[0] == "true")) ||
		json.Unmarshal(data, &result.Operation) != nil || !validOperation(&result.Operation, e.scope) || result.Operation.OperationType != wantType {
		return Submission{}, errEngineResponse
	}
	if build, ok := intent.(BuildRequest); ok && (result.Operation.SourceRevision == nil || *result.Operation.SourceRevision != build.SourceRevision) {
		return Submission{}, errEngineResponse
	}
	result.Replayed = status == 200
	return result, nil
}

func validSubmissionKey(key string) bool {
	return !(len(key) < 22 || len(key) > 255 || strings.IndexFunc(key, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_')
	}) >= 0)
}
