// Package testutil fakes the emma customer gateway the CLI talks to: token
// issue, the project lookup, and the /v2 commerce routes (products,
// placement, plans, orders) answered with fixtures recorded on dev and
// scrubbed (testdata/, from the SDK's testdata/dev).
package testutil

import (
	"bytes"
	"embed"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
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

// The fake scope: the ids the fixtures were scrubbed to.
var (
	CompanyID      = uuid.MustParse("11111111-1111-4111-8111-111111111111")
	ProjectGroupID = uuid.MustParse("22222222-2222-4222-8222-222222222222")
	ProjectID      = uuid.MustParse("33333333-3333-4333-8333-333333333333")
)

// Gateway is a fake customer gateway at URL()+"/v1/…": it issues tokens for
// [ClientID]/[ClientSecret], serves the app's project in GET
// /v2/companies/{company}/projects/{project} and lists it in GET /v1/projects.
// [Gateway.On] answers any other route; [Gateway.Commerce] installs the
// happy path of the /v2 routes the CLI's product, plan and apply commands
// call.
type Gateway struct {
	Server *httptest.Server

	CompanyID, ProjectGroupID, ProjectID uuid.UUID
	PermissionLevel                      string

	mu sync.Mutex
	// Token, when set, is issued instead of a JWT with the scope claims.
	token string
	// projectsStatus, when not 0, is the status both project reads answer.
	projectsStatus int
	userAgents     []string
	projectCalls   int
	routes         map[string]http.HandlerFunc
	requests       []Request
}

// Request is one request the gateway saw on a route installed with On.
type Request struct {
	Method, Path, Query string
	Body                string
}

// NewGateway starts a fake gateway, closed when t ends.
func NewGateway(t testing.TB) *Gateway {
	t.Helper()
	g := &Gateway{
		CompanyID: CompanyID, ProjectGroupID: ProjectGroupID, ProjectID: ProjectID,
		PermissionLevel: "MANAGE", routes: map[string]http.HandlerFunc{},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /external/v1/issue-token", g.issue)
	mux.HandleFunc("GET /external/v1/projects", g.projects)
	mux.HandleFunc("GET /external/v2/companies/{company}/projects/{project}", g.readProject)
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

// FailProjects makes both project reads answer status with an error envelope.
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

// ProjectCalls is the number of project reads and listings so far.
func (g *Gateway) ProjectCalls() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.projectCalls
}

func (g *Gateway) record(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		g.userAgents = append(g.userAgents, r.UserAgent())
		h := g.routes[r.Method+" "+r.URL.Path]
		g.mu.Unlock()
		if h == nil {
			next.ServeHTTP(w, r)
			return
		}
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		g.mu.Lock()
		g.requests = append(g.requests, Request{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Body: string(body)})
		g.mu.Unlock()
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
			writeJSON(w, http.StatusUnauthorized, envelope("UNAUTHORIZED", "no token"))
			return
		}
		h(w, r)
	})
}

// Scope is the path prefix of the fake project's scoped routes.
func (g *Gateway) Scope() string {
	return "/external/v2/companies/" + g.CompanyID.String() + "/project-groups/" + g.ProjectGroupID.String() +
		"/projects/" + g.ProjectID.String()
}

// On answers method and path (exact, no query) with h, replacing an earlier
// handler. A path starting with "{scope}" is under [Gateway.Scope]; one
// starting with "/v2" under /external.
func (g *Gateway) On(method, path string, h http.HandlerFunc) {
	switch {
	case strings.HasPrefix(path, "{scope}"):
		path = g.Scope() + strings.TrimPrefix(path, "{scope}")
	case strings.HasPrefix(path, "/v2/"):
		path = "/external" + path
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.routes[method+" "+path] = h
}

// Requests returns the requests seen on method and path (as On takes it).
func (g *Gateway) Requests(method, path string) []Request {
	if strings.HasPrefix(path, "{scope}") {
		path = g.Scope() + strings.TrimPrefix(path, "{scope}")
	} else if strings.HasPrefix(path, "/v2/") {
		path = "/external" + path
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []Request
	for _, r := range g.requests {
		if r.Method == method && r.Path == path {
			out = append(out, r)
		}
	}
	return out
}

// Fixture ids: the plan, orders, instances and presets the commerce
// fixtures describe.
const (
	PlanID        = "00000000-0000-4000-8000-000000000029"
	BlockedPlanID = "00000000-0000-4000-8000-0000000000b1"
	OrderID       = "00000000-0000-4000-8000-000000000109"
	// NetworkID is the network instance OrderID created.
	NetworkID = "00000000-0000-4000-8000-00000000010a"
	// DeleteOrderID is the order deleting NetworkID.
	DeleteOrderID = "00000000-0000-4000-8000-00000000012a"
	// VMID is a running virtual machine; OperateOrderID pauses, resumes or
	// reboots it.
	VMID           = "00000000-0000-4000-8000-000000000201"
	OperateOrderID = "00000000-0000-4000-8000-000000000202"
	// PresetID is a preset of the list; CreatedPresetID the one preset
	// create answers.
	PresetID        = "00000000-0000-4000-8000-00000000010e"
	CreatedPresetID = "00000000-0000-4000-8000-000000000301"
)

// Commerce installs the happy path of the /v2 routes: the catalogue (the
// network and a virtual-machine product, and the products a machine needs),
// placement, the configuration and prerequisite resolutions ([Resolution]),
// the combinations ([Combinations]), the orderable providers and their
// accounts ([AccountResolution]), the prices ([Prices]), a plan check, a plan
// saved as PlanID, its order OrderID accepted, and that order completed;
// the orders list and OrderID's changes; the instances list, NetworkID and
// VMID with their operations, and their day-2 orders accepted and
// completed; the presets list, PresetID, a preset create and delete.
func (g *Gateway) Commerce() {
	g.On("GET", "/v2/products", Reply(200, "products.json"))
	g.On("GET", "/v2/products/network", Reply(200, "product-network.json"))
	g.On("GET", "/v2/products/virtual-machine", Reply(200, "product-vm.json"))
	for _, k := range []string{"volume", "security-group", "subnet", "subnetwork", "sg-rule-emma-management"} {
		g.On("GET", "/v2/products/"+k, Reply(200, "product-"+k+".json"))
	}
	g.On("POST", "{scope}/configuration-resolutions", Resolution("configuration"))
	g.On("POST", "{scope}/prerequisite-resolutions", Resolution("prerequisite"))
	g.On("GET", "/v2/orderable-locations", Reply(200, "orderable-locations.json"))
	g.On("GET", "/v2/orderable-templates", Reply(200, "orderable-templates.json"))
	g.On("POST", "{scope}/attribute-combinations", Combinations())
	g.On("GET", "{scope}/orderable-providers", Reply(200, "orderable-providers.json"))
	g.On("POST", "{scope}/prices", Prices())
	g.On("POST", "{scope}/deployment-plan-checks", Reply(200, "plan-check.json"))
	g.On("POST", "{scope}/deployment-plans", Reply(201, "plan-created.json"))
	g.On("GET", "{scope}/deployment-plans", Reply(200, "plans.json"))
	g.On("GET", "{scope}/deployment-plans/"+PlanID, Reply(200, "plan-created.json"))
	g.On("DELETE", "{scope}/deployment-plans/"+PlanID, Reply(204, ""))
	g.On("DELETE", "{scope}/deployment-plans/"+BlockedPlanID, Reply(204, ""))
	g.On("POST", "{scope}/orders", Orders(Reply(201, "order-accepted.json"), Reply(201, "order-operate-accepted.json"),
		Reply(201, "order-delete-accepted.json")))
	g.On("GET", "{scope}/orders", Reply(200, "orders.json"))
	g.On("GET", "{scope}/orders/"+OrderID, Reply(200, "order-status-completed.json"))
	g.On("GET", "{scope}/orders/"+OrderID+"/product-instance-changes", Reply(200, "order-changes.json"))
	g.On("GET", "{scope}/orders/"+DeleteOrderID, Reply(200, "order-delete-completed.json"))
	g.On("GET", "{scope}/orders/"+OperateOrderID, Reply(200, "order-operate-completed.json"))
	g.On("GET", "{scope}/product-instances", Reply(200, "instances.json"))
	g.On("GET", "{scope}/product-instances/"+NetworkID, Reply(200, "instance.json"))
	g.On("GET", "{scope}/product-instances/"+NetworkID+"/operations", Reply(200, "instance-operations.json"))
	g.On("GET", "{scope}/product-instances/"+VMID, Reply(200, "instance-vm-on.json"))
	g.On("GET", "{scope}/product-instances/"+VMID+"/operations", Reply(200, "instance-vm-operations.json"))
	g.On("GET", "/v2/presets", Reply(200, "presets.json"))
	g.On("GET", "/v2/presets/"+PresetID, Reply(200, "preset.json"))
	g.On("POST", "/v2/presets", Reply(201, "preset-created.json"))
	g.On("DELETE", "/v2/presets/"+CreatedPresetID, Reply(204, ""))
	g.On("DELETE", "/v2/presets/"+PresetID, Reply(204, ""))
}

// Resolution answers POST …/{kind}-resolutions by the first product line
// of the body: testdata/{kind}-resolution-vm.json for a virtual-machine,
// recorded on dev for a Hetzner machine whose line is
// 00000000-0000-4000-8000-0000000e0001 (scrubbed: aws, af-south-1); for
// any other product, an answer that adds nothing. A configuration
// resolution whose only values are connectorName (the provider account
// lookup) is answered by [AccountResolution] with [Accounts].
func Resolution(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(raw))
		var body resolutionBody
		_ = json.Unmarshal(raw, &body)
		if kind == "configuration" && body.accountLookup() {
			AccountResolution(Accounts)(w, r)
			return
		}
		if len(body.Products) > 0 && body.Products[0].ProductKey == "virtual-machine" {
			Reply(200, kind+"-resolution-vm.json")(w, r)
			return
		}
		if kind == "prerequisite" {
			writeJSON(w, http.StatusOK, map[string]any{"prerequisites": []any{}})
			return
		}
		products := []map[string]any{}
		for _, p := range body.Products {
			products = append(products, map[string]any{"ephemeralId": p.EphemeralID, "productKey": p.ProductKey,
				"nodeVersionId": "00000000-0000-4000-8000-0000000006f0", "isFromRequest": true, "quantityRequired": 1})
		}
		writeJSON(w, http.StatusOK, map[string]any{"products": products, "autoResolvedAttributes": []any{},
			"openAttributes": []any{}, "resolvedByUserAttributes": []any{}})
	}
}

type resolutionBody struct {
	Products []struct {
		EphemeralID string `json:"ephemeralId"`
		ProductKey  string `json:"productKey"`
	} `json:"products"`
	Attributes []struct {
		AttributeKey string `json:"attributeKey"`
		EphemeralID  string `json:"ephemeralId"`
		Value        any    `json:"value"`
	} `json:"attributes"`
}

// accountLookup reports whether b is the provider account lookup: every
// value a connectorName.
func (b resolutionBody) accountLookup() bool {
	for _, a := range b.Attributes {
		if a.AttributeKey != "connectorName" {
			return false
		}
	}
	return len(b.Attributes) > 0
}

// Accounts are the fake project group's provider accounts per connector:
// one (derived) for aws and azure, two (left open) for gcp, none for ovh.
// The aws account is the one the machine fixtures carry.
var Accounts = map[string][]string{
	"aws":   {"00000000-0000-4000-8000-000000000701"},
	"azure": {"00000000-0000-4000-8000-000000000702"},
	"gcp":   {"00000000-0000-4000-8000-000000000703", "00000000-0000-4000-8000-000000000704"},
}

// AccountResolution answers the provider account lookup, a configuration
// resolution of virtual-machine lines each with only connectorName fixed,
// as dev does: a connector with one account gets it as providerAccountId
// resolvedBy DERIVED; one with several leaves providerAccountId open, its
// permittedValues the candidates; one with none, open and empty.
func AccountResolution(accounts map[string][]string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body resolutionBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		products, auto, open := []any{}, []any{}, []any{}
		for _, p := range body.Products {
			products = append(products, map[string]any{"ephemeralId": p.EphemeralID, "productKey": p.ProductKey, "productName": "Virtual Machine",
				"nodeVersionId": "00000000-0000-4000-8000-0000000006f1", "quantity": 1, "isFromRequest": true, "quantityRequired": 1,
				"quantityToCreate": 1, "edges": []any{}})
		}
		for _, a := range body.Attributes {
			ids := accounts[fmt.Sprint(a.Value)]
			if ids == nil {
				ids = []string{}
			}
			if len(ids) == 1 {
				auto = append(auto, map[string]any{"ephemeralId": a.EphemeralID, "attributeKey": "providerAccountId",
					"displayName": "Provider Account", "value": ids[0], "isEditable": true, "permittedValues": ids, "resolvedBy": "DERIVED"})
				continue
			}
			open = append(open, map[string]any{"ephemeralId": a.EphemeralID, "attributeKey": "providerAccountId",
				"displayName": "Provider Account", "isMandatory": true, "isPriceDefining": false, "isDisabled": false, "permittedValues": ids})
		}
		writeJSON(w, http.StatusOK, map[string]any{"products": products, "autoResolvedAttributes": auto, "openAttributes": open,
			"resolvedByUserAttributes": []any{}})
	}
}

// Combinations answers POST …/attribute-combinations: the compute types
// at a location (testdata/combinations-vm-types.json, shaped like dev's
// Hetzner hel1 answer, scrubbed to aws af-south-1) when the body combines
// providerComputeType; the rows of one type, without that column, when it
// selects it; else the machine's cpu and ram shapes. Like dev, it refuses
// an attribute both selected and combined.
func Combinations() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body struct {
			Products []struct {
				AttributeKeys []string `json:"attributeKeys"`
			} `json:"products"`
			Selections []struct {
				AttributeKey string `json:"attributeKey"`
				Value        any    `json:"value"`
			} `json:"selections"`
		}
		_ = json.Unmarshal(raw, &body)
		selected := map[string]any{}
		for _, sel := range body.Selections {
			selected[sel.AttributeKey] = sel.Value
		}
		combined := map[string]bool{}
		for _, p := range body.Products {
			for _, k := range p.AttributeKeys {
				if _, ok := selected[k]; ok {
					writeJSON(w, http.StatusBadRequest, map[string]any{"code": "BAD_REQUEST",
						"message": "Action rejected: Validation error, an attribute cannot be both selected and requested as a combination column"})
					return
				}
				combined[k] = true
			}
		}
		switch ct, ok := selected["providerComputeType"]; {
		case ok:
			writeJSON(w, http.StatusOK, computeTypeRows(fmt.Sprint(ct)))
		case combined["providerComputeType"]:
			Reply(200, "combinations-vm-types.json")(w, r)
		default:
			Reply(200, "combinations-vm.json")(w, r)
		}
	}
}

// computeTypeRows is the page of combinations-vm-types.json's rows of
// compute type ct, without the providerComputeType column.
func computeTypeRows(ct string) map[string]any {
	type value struct {
		EphemeralID  string `json:"ephemeralId"`
		AttributeKey string `json:"attributeKey"`
		Value        any    `json:"value"`
	}
	var pg struct {
		Content []struct {
			Values []value `json:"values"`
		} `json:"content"`
	}
	if err := json.Unmarshal(Fixture("combinations-vm-types.json"), &pg); err != nil {
		panic(err)
	}
	rows := []map[string][]value{}
	for _, row := range pg.Content {
		var keep []value
		match := false
		for _, v := range row.Values {
			if v.AttributeKey == "providerComputeType" {
				match = fmt.Sprint(v.Value) == ct
				continue
			}
			keep = append(keep, v)
		}
		if match {
			rows = append(rows, map[string][]value{"values": keep})
		}
	}
	return map[string]any{"content": rows, "totalElements": len(rows), "totalPages": 1, "number": 0, "size": len(rows)}
}

// Prices answers POST …/prices by the cpuType of the first line:
// testdata/price-vm-{shared,standard,hpc}.json (shaped like dev's answers
// for a machine and its system volume, scrubbed), SHARED when the line has
// none. With candidates.perPlace above 1 it answers
// price-vm-{cpuType}-per-place.json where there is one (the broker v0.2.1
// shape: a place's other machines as variants <key>#2, #3, … ranked with
// the rest), keeping at most perPlace variants per place. {{line0}} and
// {{line1}} in the fixture are the request's first two lines' ephemeralIds.
func Prices() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Products []struct {
				EphemeralID string `json:"ephemeralId"`
				Attributes  []struct {
					AttributeKey string `json:"attributeKey"`
					Value        any    `json:"value"`
				} `json:"attributes"`
			} `json:"products"`
			Candidates struct {
				PerPlace *int `json:"perPlace"`
			} `json:"candidates"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		cpuType := "shared"
		for i, p := range body.Products {
			for _, a := range p.Attributes {
				if i == 0 && a.AttributeKey == "cpuType" {
					cpuType = strings.ToLower(fmt.Sprint(a.Value))
				}
			}
		}
		name := "price-vm-" + cpuType + ".json"
		perPlace := 1
		if body.Candidates.PerPlace != nil && *body.Candidates.PerPlace > 1 {
			perPlace = *body.Candidates.PerPlace
			if _, err := fixtures.Open("testdata/price-vm-" + cpuType + "-per-place.json"); err == nil {
				name = "price-vm-" + cpuType + "-per-place.json"
			}
		}
		out := string(Fixture(name))
		if perPlace > 1 {
			out = keepPerPlace(out, perPlace)
		}
		for i, p := range body.Products {
			out = strings.ReplaceAll(out, fmt.Sprintf("{{line%d}}", i), p.EphemeralID)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(out))
	}
}

// keepPerPlace drops from a price answer the variants ranked below n at
// their place: <key>#k with k > n.
func keepPerPlace(answer string, n int) string {
	var p map[string]any
	if err := json.Unmarshal([]byte(answer), &p); err != nil {
		panic(err)
	}
	variants, _ := p["variants"].([]any)
	kept := []any{}
	for _, v := range variants {
		id := fmt.Sprint(v.(map[string]any)["variantId"])
		if i := strings.LastIndex(id, "#"); i >= 0 {
			if k, err := strconv.Atoi(id[i+1:]); err == nil && k > n {
				continue
			}
		}
		kept = append(kept, v)
	}
	p["variants"] = kept
	b, err := json.Marshal(p)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// Orders answers POST …/orders by the body: an order from a plan with
// fromPlan, an inline DELETE with del, any other inline order with inline.
func Orders(fromPlan, inline, del http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch {
		case strings.Contains(string(body), `"deploymentPlanId"`):
			fromPlan(w, r)
		case strings.Contains(string(body), `"operationType":"DELETE"`):
			del(w, r)
		default:
			inline(w, r)
		}
	}
}

//go:embed testdata/*.json
var fixtures embed.FS

// Fixture returns testdata/name; it panics on an unknown name.
func Fixture(name string) []byte {
	b, err := fixtures.ReadFile("testdata/" + name)
	if err != nil {
		panic(err)
	}
	return b
}

// Reply answers status with body: a fixture name ending in .json, raw JSON,
// or nothing when body is "".
func Reply(status int, body string) http.HandlerFunc {
	raw := []byte(body)
	if strings.HasSuffix(body, ".json") {
		raw = Fixture(body)
	}
	return func(w http.ResponseWriter, _ *http.Request) {
		if len(raw) > 0 {
			w.Header().Set("Content-Type", "application/json")
		}
		w.WriteHeader(status)
		_, _ = w.Write(raw)
	}
}

// Sequence answers the n-th call with hs[n], and every call after the last
// with the last.
func Sequence(hs ...http.HandlerFunc) http.HandlerFunc {
	var mu sync.Mutex
	n := 0
	return func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		h := hs[min(n, len(hs)-1)]
		n++
		mu.Unlock()
		h(w, r)
	}
}

// PlanChanged is the broker's 409 refusing an order whose plan changed,
// carrying the plan as it is now (a fixture name).
func PlanChanged(planFixture string) http.HandlerFunc {
	body := `{"code":"CONFLICT","message":"The plan changed since it was confirmed","details":{"reason":"ERR_PLAN_CHANGED_RECONFIRM","plan":` +
		string(Fixture(planFixture)) + `}}`
	return Reply(409, body)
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

// refused counts a project call and answers it when the caller has no token or
// the calls are set to fail.
func (g *Gateway) refused(w http.ResponseWriter, r *http.Request) bool {
	g.mu.Lock()
	g.projectCalls++
	status := g.projectsStatus
	g.mu.Unlock()
	if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
		writeJSON(w, http.StatusUnauthorized, envelope("UNAUTHORIZED", "no token"))
		return true
	}
	if status != 0 {
		writeJSON(w, status, map[string]any{"code": "FAILED", "message": "projects failed", "details": map[string]any{"reason": "TEST"}})
		return true
	}
	return false
}

// readProject serves the app's own project; any other company or project is
// refused, as the gateway refuses it.
func (g *Gateway) readProject(w http.ResponseWriter, r *http.Request) {
	if g.refused(w, r) {
		return
	}
	if r.PathValue("company") != g.CompanyID.String() || r.PathValue("project") != g.ProjectID.String() {
		writeJSON(w, http.StatusForbidden, envelope("FORBIDDEN", "not the app's project"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id": g.ProjectID, "companyId": g.CompanyID, "projectGroupId": g.ProjectGroupID, "name": "fake project",
	})
}

func (g *Gateway) projects(w http.ResponseWriter, r *http.Request) {
	if g.refused(w, r) {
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
