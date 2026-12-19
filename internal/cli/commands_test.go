package cli

import (
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/emma-community/emma-cli-v3/internal/config"
	"github.com/emma-community/emma-cli-v3/internal/exitcode"
	"github.com/emma-community/emma-cli-v3/internal/testutil"
)

func TestLogin_SavesContextWithPerms(t *testing.T) {
	gw := testutil.NewGateway(t)
	h := newHarness(t)
	r := h.run("auth", "login", "--context", "dev", "--api-url", gw.URL(),
		"--client-id", testutil.ClientID, "--client-secret", testutil.ClientSecret, "-o", "json")
	if r.code != 0 {
		t.Fatalf("code %d: %s", r.code, r.err)
	}
	m := decode(t, r.out)
	if m["context"] != "dev" || m["projectId"] != gw.ProjectID.String() || m["permissionLevel"] != "MANAGE" {
		t.Errorf("identity %v", m)
	}
	if !strings.Contains(r.err, `context "dev" saved`) {
		t.Errorf("stderr %q", r.err)
	}
	cfg := h.config()
	ctx := cfg.Context("dev")
	if cfg.CurrentContext != "dev" || ctx == nil || ctx.ClientSecret != testutil.ClientSecret || ctx.APIURL != gw.URL() || ctx.Contour != "" {
		t.Fatalf("config %+v", cfg)
	}
	if runtime.GOOS != "windows" {
		fi, _ := os.Stat(h.cfgPath)
		di, _ := os.Stat(filepath.Dir(h.cfgPath))
		if fi.Mode().Perm() != 0o600 || di.Mode().Perm() != 0o700 {
			t.Errorf("modes %v %v", fi.Mode().Perm(), di.Mode().Perm())
		}
	}
	for _, ua := range gw.UserAgents() {
		if !strings.HasPrefix(ua, "emma-go-sdk-v3/") || !strings.Contains(ua, " emma-cli/") {
			t.Errorf("user agent %q", ua)
		}
	}
}

func TestLogin_SecretSources(t *testing.T) {
	gw := testutil.NewGateway(t)
	base := []string{"auth", "login", "--api-url", gw.URL(), "--client-id", testutil.ClientID}

	h := newHarness(t)
	h.stdin = testutil.ClientSecret + "\n"
	if r := h.run(append(base, "--client-secret-stdin")...); r.code != 0 {
		t.Errorf("stdin: %d %s", r.code, r.err)
	}
	if h.config().Context("default") == nil {
		t.Error("no default context")
	}

	h = newHarness(t)
	h.stdin = ""
	if r := h.run(append(base, "--client-secret-stdin")...); r.code != exitcode.Usage || !strings.Contains(r.err, "stdin is empty") {
		t.Errorf("empty stdin: %d %s", r.code, r.err)
	}

	h = newHarness(t)
	h.env["EMMA_CLIENT_SECRET"] = testutil.ClientSecret
	if r := h.run(append(base, "-o", "name")...); r.code != 0 || r.out != gw.ProjectID.String()+"\n" {
		t.Errorf("env: %d %q %s", r.code, r.out, r.err)
	}

	h = newHarness(t)
	h.tty, h.password = true, testutil.ClientSecret
	if r := h.run(base...); r.code != 0 || !strings.Contains(r.err, "Client secret: ") {
		t.Errorf("tty prompt: %d %s", r.code, r.err)
	}

	h = newHarness(t)
	h.tty, h.password = true, ""
	if r := h.run(base...); r.code != exitcode.Usage || !strings.Contains(r.err, "secret is empty") {
		t.Errorf("empty prompt: %d %s", r.code, r.err)
	}

	// Without a terminal the CLI never prompts: it names the flags.
	h = newHarness(t)
	h.stdin = testutil.ClientSecret + "\n"
	r := h.run(base...)
	if r.code != exitcode.Usage || !strings.Contains(r.err, "pass --client-secret or --client-secret-stdin") || strings.Contains(r.err, "Client secret: ") {
		t.Errorf("no tty: %d %s", r.code, r.err)
	}
	if _, err := os.Stat(h.cfgPath); err == nil {
		t.Error("config written after a refused prompt")
	}
}

func TestLogin_Validation(t *testing.T) {
	gw := testutil.NewGateway(t)
	h := newHarness(t)
	sec := "--client-secret=" + testutil.ClientSecret
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"--client-secret=x"}, "--client-id is required"},
		{[]string{"--client-id=x", "--contour=qa", sec}, "want dev, staging or prod"},
		{[]string{"--client-id=x", "--api-url", gw.URL(), "--project-group=nope", sec}, "not a UUID"},
		{[]string{"--client-id=x", "--api-url", gw.URL(), "--project=nope", sec}, "--project \"nope\" is not a UUID"},
		{[]string{"--client-id=x", "--api-url", "ftp://x", sec}, "WithBaseURL"},
		{[]string{"--client-id=x", "--client-secret=a", "--client-secret-stdin"}, "none of the others"},
		{[]string{"--client-id=x", "--contour=dev", "--api-url=http://x", sec}, "none of the others"},
	}
	for _, c := range cases {
		r := h.run(append([]string{"auth", "login"}, c.args...)...)
		if r.code != exitcode.Usage || !strings.Contains(r.err, c.want) {
			t.Errorf("%v: %d %s", c.args, r.code, r.err)
		}
	}
}

func TestLogin_BadCredentialsSaveNothing(t *testing.T) {
	gw := testutil.NewGateway(t)
	h := newHarness(t)
	r := h.run("-o", "json", "auth", "login", "--api-url", gw.URL(), "--client-id", "wrong", "--client-secret", "wrong")
	if r.code != exitcode.Auth {
		t.Fatalf("code %d: %s", r.code, r.err)
	}
	m := decode(t, r.err)
	if m["status"] != float64(401) || m["code"] != "UNAUTHORIZED" || !strings.Contains(m["error"].(string), "nothing saved") {
		t.Errorf("error %v", m)
	}
	if _, err := os.Stat(h.cfgPath); err == nil {
		t.Error("config written after a failed login")
	}
}

func TestLogin_ReloginKeepsContourAndGroup(t *testing.T) {
	gw := testutil.NewGateway(t)
	h := newHarness(t)
	group := gw.ProjectGroupID.String()
	h.writeConfig(&config.Config{CurrentContext: "dev", Contexts: []config.Context{
		{Name: "dev", APIURL: gw.URL(), ClientID: "old", ClientSecret: "old", ProjectGroup: group},
	}})
	r := h.run("auth", "login", "--client-id", testutil.ClientID, "--client-secret", testutil.ClientSecret)
	if r.code != 0 {
		t.Fatalf("%d %s", r.code, r.err)
	}
	ctx := h.config().Context("dev")
	if ctx.APIURL != gw.URL() || ctx.ProjectGroup != group || ctx.ClientID != testutil.ClientID {
		t.Errorf("context %+v", ctx)
	}
	if gw.ProjectCalls() != 0 {
		t.Error("a pinned group was looked up")
	}

	// A login naming a contour replaces the api-url. The fake answers for
	// every host, so the dev URL never leaves the process.
	h = newHarness(t)
	h.http = gw.Client()
	h.writeConfig(&config.Config{Contexts: []config.Context{{Name: "x", APIURL: "http://127.0.0.1:1/external"}}})
	r = h.run("auth", "login", "--context", "x", "--contour", "dev", "--client-id", testutil.ClientID,
		"--client-secret", testutil.ClientSecret, "--project-group", group, "-o", "json")
	if m := decode(t, r.out); r.code != 0 || m["apiUrl"] != "https://api.dev.emma.ms/external" {
		t.Errorf("contour: %d %s %s", r.code, r.out, r.err)
	}
	if ctx := h.config().Context("x"); ctx.Contour != "dev" || ctx.APIURL != "" || ctx.ProjectGroup != group {
		t.Errorf("contour context %+v", ctx)
	}
	// With neither, a new context defaults to prod.
	h = newHarness(t)
	h.http = gw.Client()
	r = h.run("auth", "login", "--client-id", testutil.ClientID, "--client-secret", testutil.ClientSecret, "-o", "json")
	if m := decode(t, r.out); r.code != 0 || m["apiUrl"] != "https://api.emma.ms/external" || h.config().Context("default").Contour != "prod" {
		t.Errorf("default prod: %d %s %s", r.code, r.out, r.err)
	}

	h = newHarness(t)
	r = h.run("auth", "login", "--client-id", "a", "--client-secret", "b", "--api-url", "http://127.0.0.1:1/external")
	if r.code != exitcode.Unknown {
		t.Errorf("unreachable gateway: %d %s", r.code, r.err)
	}
}

func TestLogout(t *testing.T) {
	gw := testutil.NewGateway(t)
	h := newHarness(t)
	h.login(gw, "dev")
	h.login(gw, "other")

	// No terminal, no --yes: refuse without prompting.
	r := h.run("auth", "logout", "--context", "dev")
	if r.code != exitcode.Usage || !strings.Contains(r.err, "pass --yes") || strings.Contains(r.err, "[y/N]") {
		t.Errorf("no tty: %d %s", r.code, r.err)
	}
	// A terminal and a "no".
	h.tty, h.stdin = true, "n\n"
	if r := h.run("auth", "logout", "--context", "dev"); r.code != exitcode.Usage || !strings.Contains(r.err, "aborted") {
		t.Errorf("declined: %d %s", r.code, r.err)
	}
	// A terminal and a "yes".
	h.stdin = "y\n"
	if r := h.run("auth", "logout", "--context", "dev", "-o", "name"); r.code != 0 || r.out != "dev\n" {
		t.Errorf("confirmed: %d %q %s", r.code, r.out, r.err)
	}
	h.tty = false
	// --yes logs out of the current context.
	r = h.run("auth", "logout", "--yes", "-o", "json")
	if m := decode(t, r.out); r.code != 0 || m["context"] != "other" || m["removed"] != true {
		t.Errorf("--yes: %d %s %s", r.code, r.out, r.err)
	}
	if cfg := h.config(); len(cfg.Contexts) != 0 || cfg.CurrentContext != "" {
		t.Errorf("config %+v", cfg)
	}
	if r := h.run("auth", "logout", "--yes"); r.code != exitcode.Usage || !strings.Contains(r.err, "no current context") {
		t.Errorf("nothing to log out: %d %s", r.code, r.err)
	}
	if r := h.run("auth", "logout", "--yes", "--context", "ghost"); r.code != exitcode.Usage || !strings.Contains(r.err, "no such context") {
		t.Errorf("unknown: %d %s", r.code, r.err)
	}
	h.login(gw, "dev")
	if r := h.run("auth", "logout", "--yes"); r.code != 0 || !strings.Contains(r.out, "Logged out") {
		t.Errorf("table: %d %q", r.code, r.out)
	}
}

func TestWhoami_Formats(t *testing.T) {
	gw := testutil.NewGateway(t)
	h := newHarness(t)
	h.login(gw, "dev")

	r := h.run("whoami")
	for _, want := range []string{"Context:", "dev", gw.CompanyID.String(), gw.ProjectGroupID.String(), gw.ProjectID.String(), "MANAGE", gw.URL()} {
		if !strings.Contains(r.out, want) {
			t.Errorf("table lacks %q:\n%s", want, r.out)
		}
	}
	m := decode(t, h.run("whoami", "-o", "json").out)
	want := map[string]any{
		"context": "dev", "apiUrl": gw.URL(), "companyId": gw.CompanyID.String(),
		"projectGroupId": gw.ProjectGroupID.String(), "projectId": gw.ProjectID.String(), "permissionLevel": "MANAGE",
	}
	for k, v := range want {
		if m[k] != v {
			t.Errorf("json %s = %v, want %v", k, m[k], v)
		}
	}
	if r := h.run("whoami", "-o", "yaml"); !strings.Contains(r.out, "permissionLevel: MANAGE\n") || !strings.Contains(r.out, "context: dev\n") {
		t.Errorf("yaml %q", r.out)
	}
	if r := h.run("whoami", "-o", "name"); r.out != gw.ProjectID.String()+"\n" {
		t.Errorf("name %q", r.out)
	}
}

// An app granted several projects or the whole company: its token carries the
// company and no project or level, and the gateway refuses it the project list.
func claimlessGateway(t *testing.T) *testutil.Gateway {
	gw := testutil.NewGateway(t)
	gw.IssueToken(testutil.JWT(map[string]any{"companyGlobalId": gw.CompanyID.String()}))
	gw.FailProjects(http.StatusForbidden)
	return gw
}

func TestLogin_ClaimlessKeyNeedsProjectAndGroup(t *testing.T) {
	gw := claimlessGateway(t)
	project, group := uuid.New(), uuid.New()
	login := []string{"auth", "login", "--api-url", gw.URL(), "--client-id", testutil.ClientID,
		"--client-secret", testutil.ClientSecret}

	h := newHarness(t)
	for name, extra := range map[string][]string{
		"neither":    nil,
		"no group":   {"--project", project.String()},
		"group only": {"--project-group", group.String()},
	} {
		r := h.run(append(login, extra...)...)
		if r.code != exitcode.Usage || !strings.Contains(r.err, "emma config set project UUID") {
			t.Errorf("%s: %d %s", name, r.code, r.err)
		}
	}
	if _, err := os.Stat(h.cfgPath); err == nil {
		t.Error("config written without a project")
	}

	r := h.run(append(login, "--project", project.String(), "--project-group", group.String(), "-o", "json")...)
	if r.code != 0 {
		t.Fatalf("%d %s", r.code, r.err)
	}
	m := decode(t, r.out)
	want := map[string]any{"companyId": gw.CompanyID.String(), "projectGroupId": group.String(),
		"projectId": project.String(), "permissionLevel": ""}
	for k, v := range want {
		if m[k] != v {
			t.Errorf("json %s = %v, want %v", k, m[k], v)
		}
	}
	if ctx := h.config().Context("default"); ctx.Project != project.String() || ctx.ProjectGroup != group.String() {
		t.Errorf("context %+v", ctx)
	}
	if gw.ProjectCalls() != 0 {
		t.Error("the project list was read for an app without a project")
	}

	// The environment picks another project over the file's.
	other := uuid.New()
	h.env = map[string]string{"EMMA_PROJECT_ID": other.String()}
	if m := decode(t, h.run("whoami", "-o", "json").out); m["projectId"] != other.String() {
		t.Errorf("env project: %v", m)
	}

	// Calls go to the chosen project.
	gw.ProjectID, gw.ProjectGroupID = other, group
	gw.On("GET", "{scope}/orders/"+testutil.OperateOrderID, testutil.Reply(200, "order-operate-completed.json"))
	if r := h.run("order", "get", testutil.OperateOrderID, "-o", "json"); r.code != 0 {
		t.Errorf("order get in the chosen project: %d %s", r.code, r.err)
	}
	if n := len(gw.Requests("GET", "{scope}/orders/"+testutil.OperateOrderID)); n != 1 {
		t.Errorf("requests in the chosen project: %d, want 1", n)
	}
}

func TestLogin_ClaimlessKeyFromTheEnvironment(t *testing.T) {
	gw := claimlessGateway(t)
	project, group := uuid.New(), uuid.New()
	h := newHarness(t)
	h.env = map[string]string{"EMMA_PROJECT_ID": project.String(), "EMMA_PROJECT_GROUP_ID": group.String()}
	r := h.run("auth", "login", "--api-url", gw.URL(), "--client-id", testutil.ClientID,
		"--client-secret", testutil.ClientSecret, "-o", "json")
	if m := decode(t, r.out); r.code != 0 || m["projectId"] != project.String() || m["projectGroupId"] != group.String() {
		t.Fatalf("%d %s %s", r.code, r.out, r.err)
	}
	if ctx := h.config().Context("default"); ctx.Project != "" || ctx.ProjectGroup != "" {
		t.Errorf("the environment's project was saved: %+v", ctx)
	}
}

func TestWhoami_ProjectClaimWinsOverConfig(t *testing.T) {
	gw := testutil.NewGateway(t)
	h := newHarness(t)
	h.login(gw, "dev")
	if r := h.run("config", "set", "project", uuid.NewString()); r.code != 0 {
		t.Fatalf("%d %s", r.code, r.err)
	}
	m := decode(t, h.run("whoami", "-o", "json").out)
	if m["projectId"] != gw.ProjectID.String() || m["permissionLevel"] != "MANAGE" {
		t.Errorf("json %v", m)
	}
}

func TestWhoami_EnvWinsOverFile(t *testing.T) {
	gw := testutil.NewGateway(t)
	h := newHarness(t)
	h.writeConfig(&config.Config{CurrentContext: "dev", Contexts: []config.Context{
		{Name: "dev", APIURL: "http://127.0.0.1:1/external", ClientID: "file-id", ClientSecret: "file-secret"},
	}})
	h.env = map[string]string{
		"EMMA_API_URL": gw.URL(), "EMMA_CLIENT_ID": testutil.ClientID, "EMMA_CLIENT_SECRET": testutil.ClientSecret,
		"EMMA_PROJECT_GROUP_ID": gw.ProjectGroupID.String(),
	}
	r := h.run("whoami", "-o", "json")
	if r.code != 0 {
		t.Fatalf("%d %s", r.code, r.err)
	}
	if m := decode(t, r.out); m["apiUrl"] != gw.URL() || m["projectGroupId"] != gw.ProjectGroupID.String() {
		t.Errorf("json %v", m)
	}
	if gw.ProjectCalls() != 0 {
		t.Error("env group not used")
	}

	// Environment only, no config file at all.
	h = newHarness(t)
	h.env = map[string]string{"EMMA_API_URL": gw.URL(), "EMMA_CLIENT_ID": testutil.ClientID, "EMMA_CLIENT_SECRET": testutil.ClientSecret}
	if r := h.run("whoami"); r.code != 0 || !strings.Contains(r.out, "(environment)") {
		t.Errorf("env only: %d %q %s", r.code, r.out, r.err)
	}
}

func TestWhoami_Errors(t *testing.T) {
	gw := testutil.NewGateway(t)

	h := newHarness(t)
	if r := h.run("whoami"); r.code != exitcode.Auth || !strings.Contains(r.err, "not logged in") {
		t.Errorf("no creds: %d %s", r.code, r.err)
	}
	if r := h.run("whoami", "--context", "ghost"); r.code != exitcode.Usage || !strings.Contains(r.err, "get-contexts") {
		t.Errorf("unknown context: %d %s", r.code, r.err)
	}
	h.env["EMMA_PROJECT_GROUP_ID"] = "bad"
	h.env["EMMA_CLIENT_ID"], h.env["EMMA_CLIENT_SECRET"] = "a", "b"
	if r := h.run("whoami"); r.code != exitcode.Usage {
		t.Errorf("bad env group: %d %s", r.code, r.err)
	}

	h = newHarness(t)
	h.login(gw, "dev")
	gw.FailProjects(http.StatusForbidden)
	r := h.run("whoami", "-o", "json")
	if m := decode(t, r.err); r.code != exitcode.Auth || m["status"] != float64(403) {
		t.Errorf("403: %d %s", r.code, r.err)
	}
	gw.FailProjects(http.StatusBadRequest)
	if r := h.run("whoami", "-o", "json"); r.code != exitcode.APIRefusal {
		t.Errorf("400: %d %s", r.code, r.err)
	}
	gw.FailProjects(http.StatusBadGateway)
	if r := h.run("whoami"); r.code != exitcode.Unknown {
		t.Errorf("502: %d %s", r.code, r.err)
	}
	gw.FailProjects(0)
	gw.IssueToken("opaque-user-token")
	if r := h.run("whoami"); r.code != exitcode.Auth || !strings.Contains(r.err, "scope claims") {
		t.Errorf("no claims: %d %s", r.code, r.err)
	}
}

func TestConfigCommands(t *testing.T) {
	gw := testutil.NewGateway(t)
	h := newHarness(t)
	h.login(gw, "dev")
	h.login(gw, "prod")

	// view never prints a secret, in any format.
	for _, f := range []string{"table", "json", "yaml", "name"} {
		r := h.run("config", "view", "-o", f)
		if r.code != 0 || strings.Contains(r.out, testutil.ClientSecret) {
			t.Errorf("view -o %s leaks or fails: %d %s", f, r.code, r.out)
		}
	}
	if r := h.run("config", "view"); !strings.Contains(r.out, "current-context: prod") || !strings.Contains(r.out, "client-secret: REDACTED") {
		t.Errorf("view: %s", r.out)
	}
	if r := h.run("config", "view", "-o", "name"); r.out != "dev\nprod\n" {
		t.Errorf("view names %q", r.out)
	}

	r := h.run("config", "get-contexts")
	if !strings.Contains(r.out, "CURRENT") || !strings.Contains(r.out, "*   ") {
		t.Errorf("get-contexts: %s", r.out)
	}
	m := decode(t, h.run("config", "get-contexts", "-o", "json").out)
	if items, _ := m["items"].([]any); len(items) != 2 || m["total"] != float64(2) || m["size"] != float64(2) || m["page"] != float64(0) {
		t.Errorf("list shape %v", m)
	}
	if strings.Contains(h.run("config", "get-contexts", "-o", "json").out, testutil.ClientSecret) {
		t.Error("get-contexts leaks the secret")
	}

	if r := h.run("config", "use-context", "dev", "-o", "json"); r.code != 0 || decode(t, r.out)["current-context"] != "dev" {
		t.Errorf("use-context: %d %s %s", r.code, r.out, r.err)
	}
	if h.config().CurrentContext != "dev" {
		t.Error("current not switched")
	}
	if r := h.run("config", "use-context", "ghost"); r.code != exitcode.Usage {
		t.Errorf("use unknown: %d", r.code)
	}

	g := uuid.NewString()
	p := uuid.NewString()
	for _, kv := range [][2]string{{"project-group", g}, {"project", p}, {"contour", "staging"}, {"api-url", gw.URL()}} {
		if r := h.run("config", "set", kv[0], kv[1]); r.code != 0 || !strings.Contains(r.out, "set.") {
			t.Errorf("set %s: %d %s", kv[0], r.code, r.err)
		}
	}
	ctx := h.config().Context("dev")
	if ctx.ProjectGroup != g || ctx.Project != p || ctx.Contour != "staging" || ctx.APIURL != gw.URL() {
		t.Errorf("after set: %+v", ctx)
	}
	if r := h.run("config", "get-contexts"); !strings.Contains(r.out, "PROJECT") || !strings.Contains(r.out, p) {
		t.Errorf("get-contexts lacks the project: %s", r.out)
	}
	r = h.run("config", "set", "project-group", "", "-o", "json")
	if m := decode(t, r.out); r.code != 0 || m["project-group"] != nil || m["client-secret"] != "REDACTED" {
		t.Errorf("unset group: %d %s", r.code, r.out)
	}
	r = h.run("config", "set", "project", "", "-o", "json")
	if m := decode(t, r.out); r.code != 0 || m["project"] != nil {
		t.Errorf("unset project: %d %s", r.code, r.out)
	}
	for _, kv := range [][2]string{{"contour", "qa"}, {"project-group", "x"}, {"project", "x"},
		{"project", uuid.Nil.String()}, {"client-secret", "x"}} {
		if r := h.run("config", "set", kv[0], kv[1]); r.code != exitcode.Usage {
			t.Errorf("set %v accepted", kv)
		}
	}
	if r := h.run("config", "set", "contour", "dev", "--context", "ghost"); r.code != exitcode.Usage || !strings.Contains(r.err, "no context to set") {
		t.Errorf("set on unknown: %d %s", r.code, r.err)
	}

	// The microVM key is read from stdin only and never printed.
	if r := h.run("config", "set", "microvm-domain", testutil.MicroVMDomain); r.code != 0 {
		t.Errorf("set microvm-domain: %d %s", r.code, r.err)
	}
	if r := h.run("config", "set", "microvm-domain", "https://x"); r.code != exitcode.Usage || !strings.Contains(r.err, "bare domain") {
		t.Errorf("set bad microvm-domain: %d %s", r.code, r.err)
	}
	if r := h.run("config", "set", "microvm-api-key", testutil.MicroVMAPIKey); r.code != exitcode.Usage || !strings.Contains(r.err, "pass - and the key on stdin") {
		t.Errorf("key as an argument: %d %s", r.code, r.err)
	}
	h.stdin = ""
	if r := h.run("config", "set", "microvm-api-key", "-"); r.code != exitcode.Usage || !strings.Contains(r.err, "stdin is empty") {
		t.Errorf("empty stdin: %d %s", r.code, r.err)
	}
	h.stdin = testutil.MicroVMAPIKey + "\n"
	r = h.run("config", "set", "microvm-api-key", "-", "-o", "json")
	if m := decode(t, r.out); r.code != 0 || m["microvm-api-key"] != "REDACTED" || m["microvm-domain"] != testutil.MicroVMDomain {
		t.Errorf("set microvm-api-key: %d %s %s", r.code, r.out, r.err)
	}
	if ctx := h.config().Context("dev"); ctx.MicroVMAPIKey != testutil.MicroVMAPIKey || ctx.MicroVMDomain != testutil.MicroVMDomain {
		t.Errorf("after microVM set: %+v", ctx)
	}
	// On a terminal the key is typed without echo.
	h.tty, h.password, h.stdin = true, "typed-key", ""
	if r := h.run("config", "set", "microvm-api-key", "-"); r.code != 0 || h.config().Context("dev").MicroVMAPIKey != "typed-key" || strings.Contains(r.out+r.err, "typed-key") {
		t.Errorf("set microvm-api-key on a terminal: %d %s %s", r.code, r.out, r.err)
	}
	h.tty, h.password = false, ""
	for _, f := range []string{"table", "json", "yaml"} {
		if r := h.run("config", "view", "-o", f); strings.Contains(r.out, testutil.MicroVMAPIKey) || !strings.Contains(r.out, "REDACTED") {
			t.Errorf("view -o %s leaks the microVM key: %s", f, r.out)
		}
	}
	if r := h.run("config", "set", "microvm-key", "x"); r.code != exitcode.Usage || !strings.Contains(r.err, "microvm-domain, microvm-api-key") {
		t.Errorf("unknown key: %d %s", r.code, r.err)
	}

	h = newHarness(t)
	if r := h.run("config", "get-contexts"); r.code != 0 || r.out != "No items found.\n" {
		t.Errorf("empty: %q", r.out)
	}
}

func TestConfigSaveFailure(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX modes")
	}
	gw := testutil.NewGateway(t)
	h := newHarness(t)
	h.login(gw, "dev")
	dir := filepath.Dir(h.cfgPath)
	if err := os.Chmod(dir, 0o500); err != nil { //nolint:gosec // a read-only directory is the point of the test
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) }) //nolint:gosec // restore the directory the test made read-only
	for _, args := range [][]string{
		{"config", "use-context", "dev"}, {"config", "set", "contour", "dev"}, {"auth", "logout", "--yes"},
		{"auth", "login", "--client-id", testutil.ClientID, "--client-secret", testutil.ClientSecret},
	} {
		if r := h.run(args...); r.code != exitcode.Usage || !strings.Contains(r.err, "writing config") {
			t.Errorf("%v: %d %s", args, r.code, r.err)
		}
	}
}

// TestPresetFile_RejectsMultiDocument (C18): a second document in a preset
// file is an error naming it; nothing is sent.
func TestPresetFile_RejectsMultiDocument(t *testing.T) {
	h, gw := commerce(t)
	r := h.run("preset", "create", "-f", "testdata/presets/multi-document.yaml")
	if r.code != exitcode.Usage || !strings.Contains(r.err, "more than one document") {
		t.Errorf("exit %d: %s", r.code, r.err)
	}
	if n := len(gw.Requests("POST", "/v2/presets")); n != 0 {
		t.Errorf("%d presets sent", n)
	}
}

// TestPresetFile_FieldNamesCaseSensitive (C20): a field that differs from a
// known one only in case is refused, at the top and nested.
func TestPresetFile_FieldNamesCaseSensitive(t *testing.T) {
	for file, key := range map[string]string{"case-name.yaml": "Name", "case-nested.yaml": "ProductKey"} {
		h, gw := commerce(t)
		r := h.run("preset", "create", "-f", "testdata/presets/"+file)
		if r.code != exitcode.Usage || !strings.Contains(r.err, key) || !strings.Contains(r.err, "case") {
			t.Errorf("%s: exit %d: %s", file, r.code, r.err)
		}
		if n := len(gw.Requests("POST", "/v2/presets")); n != 0 {
			t.Errorf("%s: %d presets sent", file, n)
		}
	}
}

// TestClient_RejectsPlainHTTPBaseURL: the SDK refuses a non-loopback http://
// base URL (no bearer or secret in clear text); the CLI reports it as a usage
// error with the reason, from a flag and from the environment, and saves nothing.
func TestClient_RejectsPlainHTTPBaseURL(t *testing.T) {
	const plain = "http://api.example.com"
	h := newHarness(t)
	r := h.run("auth", "login", "--client-id=x", "--api-url", plain, "--client-secret="+testutil.ClientSecret)
	if r.code != exitcode.Usage || !strings.Contains(r.err, "must be https") {
		t.Errorf("login flag: %d %s", r.code, r.err)
	}
	if _, err := os.Stat(h.cfgPath); err == nil {
		t.Error("config written for a plain http:// URL")
	}

	h = newHarness(t)
	h.env = map[string]string{"EMMA_API_URL": plain, "EMMA_CLIENT_ID": testutil.ClientID, "EMMA_CLIENT_SECRET": testutil.ClientSecret}
	if r := h.run("whoami"); r.code != exitcode.Usage || !strings.Contains(r.err, "must be https") {
		t.Errorf("env: %d %s", r.code, r.err)
	}
}
