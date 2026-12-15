package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/emma-community/emma-cli-v3/internal/cmdutil"
	"github.com/emma-community/emma-cli-v3/internal/config"
	"github.com/emma-community/emma-cli-v3/internal/exitcode"
	"github.com/emma-community/emma-cli-v3/internal/testutil"
)

// harness runs the CLI against a temp config file, a fake environment and
// a fake terminal.
type harness struct {
	t        *testing.T
	cfgPath  string
	env      map[string]string
	stdin    string
	tty      bool
	password string
	http     *http.Client
	// configure, when set, adjusts the App before it runs.
	configure func(*App)
	// ctx, when set, is the context the command runs with.
	ctx context.Context
}

type result struct {
	out, err string
	code     int
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	return &harness{t: t, cfgPath: filepath.Join(t.TempDir(), "v3", "config.yaml"), env: map[string]string{}}
}

// testNow is the tests' clock: just under a day after the fixtures'
// instances were created (AGE 23h).
var testNow = time.Date(2026, 12, 1, 18, 4, 2, 0, time.UTC)

func (h *harness) run(args ...string) result {
	h.t.Helper()
	var out, errBuf bytes.Buffer
	streams := &cmdutil.IOStreams{
		In: strings.NewReader(h.stdin), Out: &out, Err: &errBuf,
		InTTY:        func() bool { return h.tty },
		ReadPassword: func() (string, error) { return h.password, nil },
	}
	env := map[string]string{config.EnvConfig: h.cfgPath}
	for k, v := range h.env {
		env[k] = v
	}
	app := &App{IO: streams, Getenv: func(k string) string { return env[k] }, HTTPClient: h.http,
		now: func() time.Time { return testNow }}
	if h.configure != nil {
		h.configure(app)
	}
	ctx := h.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	code := app.Run(ctx, args)
	return result{out: out.String(), err: errBuf.String(), code: code}
}

// login saves a context for gw through the real login command.
func (h *harness) login(gw *testutil.Gateway, name string) {
	h.t.Helper()
	r := h.run("auth", "login", "--context", name, "--api-url", gw.URL(),
		"--client-id", testutil.ClientID, "--client-secret", testutil.ClientSecret)
	if r.code != 0 {
		h.t.Fatalf("login: %d %s", r.code, r.err)
	}
}

func (h *harness) config() *config.Config {
	h.t.Helper()
	cfg, err := config.Load(h.cfgPath)
	if err != nil {
		h.t.Fatal(err)
	}
	return cfg
}

func (h *harness) writeConfig(cfg *config.Config) {
	h.t.Helper()
	if err := config.Save(cfg, h.cfgPath); err != nil {
		h.t.Fatal(err)
	}
}

func decode(t *testing.T, s string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatalf("not a JSON object: %v\n%s", err, s)
	}
	return m
}

func TestRun_UsageErrors(t *testing.T) {
	h := newHarness(t)
	for _, args := range [][]string{
		{"nosuch"},
		{"version", "--bogus"},
		{"version", "extra"},
		{"-o", "xml", "version"},
		{"completion", "tcsh"},
		{"completion"},
	} {
		if r := h.run(args...); r.code != exitcode.Usage || !strings.HasPrefix(r.err, "Error: ") {
			t.Errorf("%v: code %d, stderr %q", args, r.code, r.err)
		}
	}
}

func TestRun_JSONErrorShape(t *testing.T) {
	h := newHarness(t)
	r := h.run("-o", "json", "version", "--bogus")
	if r.code != exitcode.Usage || r.out != "" {
		t.Fatalf("code %d out %q", r.code, r.out)
	}
	m := decode(t, r.err)
	if len(m) != 4 || m["code"] != "USAGE" || m["status"] != nil || m["details"] != nil || m["error"] != "unknown flag: --bogus" {
		t.Errorf("shape %v", m)
	}
	r = h.run("-o", "yaml", "whoami")
	if r.code != exitcode.Auth || !strings.Contains(r.err, "code: AUTH\n") {
		t.Errorf("yaml error: %d %q", r.code, r.err)
	}
}

func TestVersion(t *testing.T) {
	h := newHarness(t)
	r := h.run("version")
	if r.code != 0 || !strings.Contains(r.out, "emma-cli") || !strings.Contains(r.out, "emma-go-sdk-v3") {
		t.Errorf("table: %+v", r)
	}
	m := decode(t, h.run("version", "-o", "json").out)
	if m["cli"] == "" || m["sdk"] == nil || m["go"] == nil {
		t.Errorf("json %v", m)
	}
	if r := h.run("version", "-o", "name"); strings.Count(r.out, "\n") != 1 {
		t.Errorf("name %q", r.out)
	}
	if r := h.run("version", "-o", "yaml"); !strings.Contains(r.out, "cli: ") || !strings.Contains(r.out, "sdk: ") {
		t.Errorf("yaml %q", r.out)
	}
}

func TestCompletion(t *testing.T) {
	h := newHarness(t)
	for shell, marker := range map[string]string{
		"bash": "__emma_", "zsh": "#compdef emma", "fish": "complete -c emma", "powershell": "Register-ArgumentCompleter",
	} {
		r := h.run("completion", shell)
		if r.code != 0 || !strings.Contains(r.out, marker) {
			t.Errorf("%s: code %d, missing %q", shell, r.code, marker)
		}
	}
}

func TestCompletion_Dynamic(t *testing.T) {
	h := newHarness(t)
	h.writeConfig(&config.Config{Contexts: []config.Context{{Name: "dev", Contour: "dev"}, {Name: "prod", Contour: "prod"}}})
	r := h.run("__complete", "config", "use-context", "d")
	if r.code != 0 || !strings.Contains(r.out, "dev\tdev") || strings.Contains(r.out, "prod") {
		t.Errorf("use-context: %q", r.out)
	}
	r = h.run("__complete", "whoami", "--context", "")
	if !strings.Contains(r.out, "dev\tdev") || !strings.Contains(r.out, "prod\tprod") {
		t.Errorf("--context: %q", r.out)
	}
	r = h.run("__complete", "whoami", "-o", "")
	if !strings.Contains(r.out, "json") || !strings.Contains(r.out, "name") {
		t.Errorf("-o: %q", r.out)
	}
	r = h.run("__complete", "auth", "login", "--contour", "")
	if !strings.Contains(r.out, "staging") {
		t.Errorf("--contour: %q", r.out)
	}
}

func TestConfigPathFlagWinsOverEnv(t *testing.T) {
	h := newHarness(t)
	other := filepath.Join(t.TempDir(), "flag.yaml")
	h.writeConfig(&config.Config{Contexts: []config.Context{{Name: "from-env"}}})
	r := h.run("--config", other, "config", "get-contexts", "-o", "name")
	if r.code != 0 || r.out != "" {
		t.Errorf("flag config: %+v", r)
	}
	if r := h.run("config", "get-contexts", "-o", "name"); r.out != "from-env\n" {
		t.Errorf("env config: %+v", r)
	}
}

func TestBrokenConfigFile(t *testing.T) {
	h := newHarness(t)
	if err := os.MkdirAll(filepath.Dir(h.cfgPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.cfgPath, []byte("contexts: [:"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"whoami"}, {"config", "view"}, {"config", "get-contexts"}, {"config", "use-context", "x"},
		{"config", "set", "contour", "dev"}, {"auth", "logout", "--yes"},
		{"auth", "login", "--client-id", "x", "--client-secret", "y"},
	} {
		if r := h.run(args...); r.code != exitcode.Usage || !strings.Contains(r.err, "parsing config") {
			t.Errorf("%v: %d %q", args, r.code, r.err)
		}
	}
}

func TestRun(t *testing.T) {
	var out bytes.Buffer
	streams := &cmdutil.IOStreams{In: strings.NewReader(""), Out: &out, Err: &out, InTTY: func() bool { return false }}
	if code := Run(context.Background(), []string{"version", "-o", "name"}, streams, func(string) string { return "" }); code != 0 || out.Len() == 0 {
		t.Errorf("code %d, out %q", code, out.String())
	}
}

// TestHTMLGatewayError (CLI-1 AC2): an HTML error page from a proxy in front
// of the API, or a 200 that is not JSON, is exit 5 "retrying is safe", with a
// bounded preview of the body, not a usage error.
func TestHTMLGatewayError(t *testing.T) {
	const page = "<html><body><h1>502 Bad Gateway</h1></body></html>"
	for _, f := range []struct{ format, suffix string }{{"table", "table"}, {"json", "json"}} {
		h, gw := commerce(t)
		gw.On("GET", "/v2/products", testutil.Reply(502, page))
		r := h.run("product", "list", "-o", f.format)
		if r.code != exitcode.Unknown {
			t.Fatalf("%s: exit %d, want 5: %s", f.format, r.code, r.err)
		}
		golden(t, "error-html-502."+f.suffix, r)
	}
	h, gw := commerce(t)
	gw.On("GET", "/v2/products", testutil.Reply(200, page))
	r := h.run("product", "list", "-o", "json")
	rep := parseReport(t, r.err)
	if r.code != exitcode.Unknown || rep.Code != "NO_USABLE_ANSWER" || !strings.Contains(rep.Error, "retrying is safe") {
		t.Errorf("an unreadable 200: exit %d, report %+v", r.code, rep)
	}
	// A broker read declares a JSON 503 (and broker main a JSON 502): a page
	// labelled JSON in its place is the API error with its status and body
	// preview (SDK v0.4.0), not a bare "undecodable api answer".
	for _, status := range []int{502, 503} {
		h, gw = commerce(t)
		gw.On("GET", "{scope}/deployment-plans/"+planID, testutil.Reply(status, page))
		r = h.run("plan", "get", planID, "-o", "json")
		rep = parseReport(t, r.err)
		if r.code != exitcode.Unknown || rep.Code != "NO_USABLE_ANSWER" || rep.Status == nil || *rep.Status != status ||
			rep.Details["bodyPreview"] != page || !strings.Contains(rep.Error, "retrying is safe") {
			t.Errorf("a broker %d page: exit %d, report %+v", status, r.code, rep)
		}
	}
	// A 429 is "try later" and says how long.
	h, gw = commerce(t)
	gw.On("GET", "/v2/products", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "7")
		testutil.Reply(429, `{"code":"TOO_MANY_REQUESTS","message":"slow down"}`)(w, r)
	})
	r = h.run("product", "list", "-o", "json")
	rep = parseReport(t, r.err)
	if r.code != exitcode.Unknown || rep.Details["retryAfterSeconds"] != float64(7) {
		t.Errorf("a 429: exit %d, report %+v", r.code, rep)
	}
}
