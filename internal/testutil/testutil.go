// Package testutil fakes the parts of the emma customer gateway that the CLI
// scaffold talks to, and builds the service-app tokens it issues.
package testutil

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
)

// Credentials the fake gateway accepts.
const (
	ClientID     = "test-client"
	ClientSecret = "test-secret"
)

// JWT returns an unsigned token whose payload is claims. The SDK decodes the
// payload without verifying the signature, as the gateway verifies it.
func JWT(claims map[string]any) string {
	enc := base64.RawURLEncoding
	payload, _ := json.Marshal(claims)
	return enc.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`)) + "." + enc.EncodeToString(payload) + ".sig"
}

// Gateway is a fake customer gateway at URL()+"/v1/…": it issues tokens for
// [ClientID]/[ClientSecret] and lists the app's project in GET /v1/projects.
type Gateway struct {
	Server *httptest.Server

	CompanyID, ProjectGroupID, ProjectID uuid.UUID
	PermissionLevel                      string

	mu sync.Mutex
	// Token, when set, is issued instead of a JWT with the scope claims.
	token string
	// projectsStatus, when not 0, is the status GET /v1/projects answers.
	projectsStatus int
	userAgents     []string
	projectCalls   int
}

// NewGateway starts a fake gateway, closed when t ends.
func NewGateway(t testing.TB) *Gateway {
	t.Helper()
	g := &Gateway{
		CompanyID: uuid.New(), ProjectGroupID: uuid.New(), ProjectID: uuid.New(),
		PermissionLevel: "MANAGE",
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /external/v1/issue-token", g.issue)
	mux.HandleFunc("GET /external/v1/projects", g.projects)
	g.Server = httptest.NewServer(g.record(mux))
	t.Cleanup(g.Server.Close)
	return g
}

// URL is the API base URL, including /external.
func (g *Gateway) URL() string { return g.Server.URL + "/external" }

// IssueToken makes the gateway issue token instead of a scoped JWT.
func (g *Gateway) IssueToken(token string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.token = token
}

// FailProjects makes GET /v1/projects answer status with an error envelope.
func (g *Gateway) FailProjects(status int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.projectsStatus = status
}

// UserAgents returns the User-Agent of every request so far.
func (g *Gateway) UserAgents() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.userAgents...)
}

// ProjectCalls is the number of GET /v1/projects calls so far.
func (g *Gateway) ProjectCalls() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.projectCalls
}

func (g *Gateway) record(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		g.userAgents = append(g.userAgents, r.UserAgent())
		g.mu.Unlock()
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func envelope(code, msg string) map[string]any {
	return map[string]any{"code": code, "message": msg}
}

func (g *Gateway) issue(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ClientID     string `json:"clientId"`
		ClientSecret string `json:"clientSecret"`
	}
	if json.NewDecoder(r.Body).Decode(&body) != nil || body.ClientID != ClientID || body.ClientSecret != ClientSecret {
		writeJSON(w, http.StatusUnauthorized, envelope("UNAUTHORIZED", "invalid client credentials"))
		return
	}
	g.mu.Lock()
	token := g.token
	g.mu.Unlock()
	if token == "" {
		token = JWT(map[string]any{
			"companyGlobalId": g.CompanyID.String(),
			"projectGlobalId": g.ProjectID.String(),
			"permissionLevel": g.PermissionLevel,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"accessToken": token, "refreshToken": "refresh", "expiresIn": 300})
}

func (g *Gateway) projects(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	g.projectCalls++
	status := g.projectsStatus
	g.mu.Unlock()
	if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
		writeJSON(w, http.StatusUnauthorized, envelope("UNAUTHORIZED", "no token"))
		return
	}
	if status != 0 {
		writeJSON(w, status, map[string]any{"code": "FAILED", "message": "projects failed", "details": map[string]any{"reason": "TEST"}})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"content": []map[string]any{
			{"globalId": uuid.New().String(), "projectGroupId": uuid.New().String()},
			{"globalId": g.ProjectID.String(), "projectGroupId": g.ProjectGroupID.String()},
		},
		"last": true,
	})
}

// Client returns an HTTP client that sends every request to the gateway,
// whatever its host, so a contour URL such as https://api.dev.emma.ms
// reaches the fake and never the network.
func (g *Gateway) Client() *http.Client {
	return &http.Client{Transport: redirect{to: g.Server.URL, next: g.Server.Client().Transport}}
}

type redirect struct {
	to   string
	next http.RoundTripper
}

func (r redirect) RoundTrip(req *http.Request) (*http.Response, error) {
	u, err := url.Parse(r.to)
	if err != nil {
		return nil, err
	}
	out := req.Clone(req.Context())
	out.URL.Scheme, out.URL.Host, out.Host = u.Scheme, u.Host, u.Host
	return r.next.RoundTrip(out)
}
