package cli

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	emma "github.com/emma-community/emma-go-sdk-v3"

	"github.com/emma-community/emma-cli-v3/internal/exitcode"
	"github.com/emma-community/emma-cli-v3/internal/testutil"
)

// oldSecret is the stored credential a failed login must neither lose nor print.
const oldSecret = "stored-secret"

// seedConfig writes a config file by hand, comment included, so that any save,
// even of the same settings, changes its bytes. It returns the bytes.
func (h *harness) seedConfig(apiURL, projectGroup string) string {
	h.t.Helper()
	body := "# kept by hand\ncurrent-context: dev\ncontexts:\n  - name: dev\n    api-url: " + apiURL +
		"\n    client-id: stored-id\n    client-secret: " + oldSecret + "\n"
	if projectGroup != "" {
		body += "    project-group: " + projectGroup + "\n"
	}
	if err := os.MkdirAll(filepath.Dir(h.cfgPath), 0o700); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(h.cfgPath, []byte(body), 0o600); err != nil {
		h.t.Fatal(err)
	}
	return body
}

// pinGroupEnv sets the variable as a shell would: for the SDK, which reads the
// process, and for the CLI's own reading.
func (h *harness) pinGroupEnv(t *testing.T, group string) {
	t.Setenv(emma.EnvProjectGroupID, group)
	h.env[emma.EnvProjectGroupID] = group
}

// loginArgs logs in with the fake gateway's good credentials.
func loginArgs(extra ...string) []string {
	return append([]string{"auth", "login", "--client-id", testutil.ClientID, "--client-secret", testutil.ClientSecret}, extra...)
}

// assertNothingSaved checks a failed login: the file as it was, and no secret
// in any output.
func (h *harness) assertNothingSaved(r result, before string) {
	h.t.Helper()
	after, err := os.ReadFile(h.cfgPath)
	if err != nil {
		h.t.Fatal(err)
	}
	if string(after) != before {
		h.t.Errorf("config changed:\n%s", after)
	}
	for _, secret := range []string{testutil.ClientSecret, oldSecret} {
		if strings.Contains(r.out+r.err, secret) {
			h.t.Errorf("the output shows a client secret: %s%s", r.out, r.err)
		}
	}
}

// TestLogin_RefusedKeySavesNothing: a key that may not read its project is not
// saved, whatever names the project group. The unpinned row is the control.
func TestLogin_RefusedKeySavesNothing(t *testing.T) {
	for _, pin := range []string{"nothing", "--project-group", emma.EnvProjectGroupID, "saved context"} {
		t.Run(pin, func(t *testing.T) {
			gw := testutil.NewGateway(t)
			gw.FailProjects(http.StatusForbidden)
			h := newHarness(t)
			group, args, saved := gw.ProjectGroupID.String(), loginArgs("-o", "json"), ""
			switch pin {
			case "--project-group":
				args = append(args, "--project-group", group)
			case emma.EnvProjectGroupID:
				h.pinGroupEnv(t, group)
			case "saved context":
				saved = group
			}
			before := h.seedConfig(gw.URL(), saved)

			r := h.run(args...)
			if r.code != exitcode.Auth {
				t.Errorf("exit %d, want %d: %s%s", r.code, exitcode.Auth, r.out, r.err)
			} else if m := decode(t, r.err); m["status"] != float64(http.StatusForbidden) || !strings.Contains(r.err, "login failed, nothing saved") {
				t.Errorf("error %s", r.err)
			}
			h.assertNothingSaved(r, before)
		})
	}
}

// TestLogin_FailedReadSavesNothing: whatever goes wrong with the read, the
// saved context stays as it was, its group included.
func TestLogin_FailedReadSavesNothing(t *testing.T) {
	refusal := `{"code":"REFUSED","message":"no"}`
	for name, c := range map[string]struct {
		answer http.HandlerFunc
		want   int
	}{
		"401":             {testutil.Reply(401, refusal), exitcode.Auth},
		"404":             {testutil.Reply(404, refusal), exitcode.Auth},
		"400":             {testutil.Reply(400, refusal), exitcode.APIRefusal},
		"500":             {testutil.Reply(500, refusal), exitcode.Unknown},
		"502":             {testutil.Reply(502, "<html>bad gateway</html>"), exitcode.Unknown},
		"no group":        {testutil.Reply(200, `{"id":"`+testutil.ProjectID.String()+`"}`), exitcode.Auth},
		"null group":      {testutil.Reply(200, `{"projectGroupId":null}`), exitcode.Auth},
		"malformed group": {testutil.Reply(200, `{"projectGroupId":"7"}`), exitcode.Auth},
		"empty body":      {testutil.Reply(200, ""), exitcode.Unknown},
		"partial body":    {testutil.Reply(200, `{"projectGroupId":"`), exitcode.Unknown},
		"dropped":         {func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }, exitcode.Unknown},
		"timeout":         {func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }, exitcode.Unknown},
	} {
		t.Run(name, func(t *testing.T) {
			gw := testutil.NewGateway(t)
			path := "/v2/companies/" + gw.CompanyID.String() + "/projects/" + gw.ProjectID.String()
			gw.On("GET", path, c.answer)
			h := newHarness(t)
			h.http = &http.Client{Timeout: 2 * time.Second}
			before := h.seedConfig(gw.URL(), uuid.NewString())

			r := h.run(loginArgs()...)
			if r.code != c.want || !strings.Contains(r.err, "login failed, nothing saved") {
				t.Errorf("exit %d, want %d: %s", r.code, c.want, r.err)
			}
			if len(gw.Requests("GET", path)) == 0 {
				t.Error("the project was not read")
			}
			h.assertNothingSaved(r, before)
		})
	}
}

func TestLogin_MalformedEnvGroupSavesNothing(t *testing.T) {
	gw := testutil.NewGateway(t)
	h := newHarness(t)
	h.pinGroupEnv(t, "nope")
	before := h.seedConfig(gw.URL(), "")
	r := h.run(loginArgs()...)
	if r.code != exitcode.Usage || !strings.Contains(r.err, emma.EnvProjectGroupID) || !strings.Contains(r.err, "login failed, nothing saved") {
		t.Errorf("%d %s", r.code, r.err)
	}
	h.assertNothingSaved(r, before)
}

// TestLogin_ReadsTheGroupWhateverPinsIt: the group read wins over every pin,
// and only the flag saves a group.
func TestLogin_ReadsTheGroupWhateverPinsIt(t *testing.T) {
	right, stale := testutil.ProjectGroupID.String(), uuid.NewString()
	for name, c := range map[string]struct {
		flag, env, saved, want string
	}{
		"flag":                       {flag: right, want: right},
		"flag, another in the env":   {flag: right, env: stale, want: right},
		"env":                        {env: stale},
		"saved context":              {saved: stale},
		"saved context, not a UUID":  {saved: "nope"},
		"flag over another in saved": {flag: right, saved: stale, want: right},
	} {
		t.Run(name, func(t *testing.T) {
			gw := testutil.NewGateway(t)
			h := newHarness(t)
			h.seedConfig(gw.URL(), c.saved)
			args := loginArgs("-o", "json")
			if c.flag != "" {
				args = append(args, "--project-group", c.flag)
			}
			if c.env != "" {
				h.pinGroupEnv(t, c.env)
			}

			r := h.run(args...)
			if r.code != 0 {
				t.Fatalf("%d %s", r.code, r.err)
			}
			if m := decode(t, r.out); m["projectGroupId"] != right {
				t.Errorf("group %v, want the one read %s", m["projectGroupId"], right)
			}
			if n := gw.ProjectCalls(); n != 1 {
				t.Errorf("project reads %d, want 1", n)
			}
			ctx := h.config().Context("dev")
			if ctx.ProjectGroup != c.want || ctx.ClientSecret != testutil.ClientSecret {
				t.Errorf("saved %+v, want group %q", ctx, c.want)
			}
		})
	}
}

// TestLogin_WrongProjectGroup: the flag is checked against the group read, not
// against another pin that happens to be right.
func TestLogin_WrongProjectGroup(t *testing.T) {
	right, wrong := testutil.ProjectGroupID.String(), uuid.NewString()
	for name, c := range map[string]struct{ env, saved string }{
		"alone":            {},
		"env is right":     {env: right},
		"context is right": {saved: right},
	} {
		t.Run(name, func(t *testing.T) {
			gw := testutil.NewGateway(t)
			h := newHarness(t)
			if c.env != "" {
				h.pinGroupEnv(t, c.env)
			}
			before := h.seedConfig(gw.URL(), c.saved)

			r := h.run(loginArgs("--project-group", wrong, "-o", "json")...)
			if r.code != exitcode.Usage {
				t.Fatalf("exit %d, want %d: %s", r.code, exitcode.Usage, r.err)
			}
			m := decode(t, r.err)
			msg, _ := m["error"].(string)
			if m["code"] != "USAGE" || !strings.Contains(msg, "login failed, nothing saved") ||
				!strings.Contains(msg, wrong) || !strings.Contains(msg, right) {
				t.Errorf("error %v", m)
			}
			h.assertNothingSaved(r, before)
		})
	}
}

func TestLogin_ProjectGroupInAnotherCase(t *testing.T) {
	gw := testutil.NewGateway(t)
	// The default fake group is all digits, which has no other case.
	gw.ProjectGroupID = uuid.MustParse("abcdefab-cdef-4abc-8def-abcdefabcdef")
	upper := strings.ToUpper(gw.ProjectGroupID.String())
	h := newHarness(t)
	r := h.run(loginArgs("--api-url", gw.URL(), "--project-group", upper)...)
	if r.code != 0 {
		t.Fatalf("%d %s", r.code, r.err)
	}
	if ctx := h.config().Context("default"); ctx.ProjectGroup != upper {
		t.Errorf("saved %+v", ctx)
	}
}

// TestLogin_Again: a second login reads the project again and overwrites the
// same context; later commands use a saved group without reading it.
func TestLogin_Again(t *testing.T) {
	gw := testutil.NewGateway(t)
	h := newHarness(t)
	first := gw.ProjectGroupID.String()
	login := loginArgs("--api-url", gw.URL())
	if r := h.run(append(login, "--project-group", first)...); r.code != 0 {
		t.Fatalf("%d %s", r.code, r.err)
	}
	if r := h.run("whoami"); r.code != 0 || gw.ProjectCalls() != 1 {
		t.Errorf("whoami: %d, project reads %d, want 1: %s", r.code, gw.ProjectCalls(), r.err)
	}

	// The project moves to another group.
	gw.ProjectGroupID = uuid.New()
	before, err := os.ReadFile(h.cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	r := h.run(append(login, "--project-group", first)...)
	if r.code != exitcode.Usage {
		t.Errorf("the old group: %d %s", r.code, r.err)
	}
	h.assertNothingSaved(r, string(before))

	r = h.run(append(login, "-o", "json")...)
	if m := decode(t, r.out); r.code != 0 || m["projectGroupId"] != gw.ProjectGroupID.String() {
		t.Fatalf("%d %s %s", r.code, r.out, r.err)
	}
	if cfg := h.config(); len(cfg.Contexts) != 1 || cfg.Contexts[0].ProjectGroup != "" {
		t.Errorf("config %+v", cfg)
	}
	if n := gw.ProjectCalls(); n != 3 {
		t.Errorf("project reads %d, want one per login", n)
	}
}

// TestLogin_WarnsOfAnotherEnvGroup: later commands let the variable win over
// the group login read, so login says when the two differ.
func TestLogin_WarnsOfAnotherEnvGroup(t *testing.T) {
	// Letters, so that the group has another case.
	group := uuid.MustParse("abcdefab-cdef-4abc-8def-abcdefabcdef")
	right, other := group.String(), uuid.NewString()
	for name, c := range map[string]struct {
		env, flag string
		warns     string // what the warning says of later commands; "" for none
	}{
		"unset":                       {},
		"the same":                    {env: right},
		"the same in another case":    {env: strings.ToUpper(right)},
		"another":                     {env: other, warns: "later commands use"},
		"another, with the flag":      {env: other, flag: right, warns: "later commands use"},
		"not a UUID, with the flag":   {env: "nope", flag: right, warns: "later commands fail"},
		"the nil UUID, with the flag": {env: uuid.Nil.String(), flag: right, warns: "later commands fail"},
	} {
		t.Run(name, func(t *testing.T) {
			gw := testutil.NewGateway(t)
			gw.ProjectGroupID = group
			h := newHarness(t)
			h.pinGroupEnv(t, c.env)
			args := loginArgs("--api-url", gw.URL(), "-o", "json")
			if c.flag != "" {
				args = append(args, "--project-group", c.flag)
			}

			r := h.run(args...)
			if r.code != 0 {
				t.Fatalf("%d %s", r.code, r.err)
			}
			if m := decode(t, r.out); m["projectGroupId"] != right {
				t.Errorf("stdout %s", r.out)
			}
			if ctx := h.config().Context("default"); ctx.ProjectGroup != c.flag {
				t.Errorf("saved %+v, want group %q", ctx, c.flag)
			}
			var warnings []string
			for _, line := range strings.Split(r.err, "\n") {
				if strings.HasPrefix(line, "Warning:") {
					warnings = append(warnings, line)
				}
			}
			if c.warns == "" {
				if len(warnings) != 0 {
					t.Errorf("warnings %q", warnings)
				}
				return
			}
			if len(warnings) != 1 || !strings.Contains(warnings[0], c.warns) || !strings.Contains(warnings[0], emma.EnvProjectGroupID) ||
				!strings.Contains(warnings[0], c.env) || !strings.Contains(warnings[0], right) {
				t.Errorf("warnings %q, stderr %s", warnings, r.err)
			}
		})
	}
}

// TestLogin_TokenWithoutProject: a key granted several projects or the whole
// company has a token that names no project. Its project and group must be
// given, and the group is still checked against the API.
func TestLogin_TokenWithoutProject(t *testing.T) {
	gw := testutil.NewGateway(t)
	project, group, other := gw.ProjectID.String(), gw.ProjectGroupID.String(), uuid.NewString()
	tests := []struct {
		name           string
		project, group string // environment
		args           []string
		refusal        string // what the usage error says is wrong; "" for a login that works
		reads          int
		savedProject   string
		savedGroup     string
	}{
		{name: "neither", refusal: "set WithProject or"},
		{name: "group only", args: []string{"--project-group", group}, refusal: "set WithProject or"},
		{name: "project only", project: project, refusal: "set WithProjectGroup or"},
		{name: "another project's group", project: project, args: []string{"--project-group", other}, refusal: other, reads: 1},
		{name: "both from the environment", project: project, group: group, reads: 1},
		{name: "group from the flag", project: project, args: []string{"--project-group", group}, reads: 1, savedGroup: group},
		{name: "project flag only", args: []string{"--project", project}, refusal: "set WithProjectGroup or"},
		{name: "project flag, group from the environment", group: group, args: []string{"--project", project}, reads: 1, savedProject: project},
		{name: "both flags", args: []string{"--project", project, "--project-group", group}, reads: 1, savedProject: project, savedGroup: group},
		{name: "project flag over the environment", project: other, args: []string{"--project", project, "--project-group", group},
			reads: 1, savedProject: project, savedGroup: group},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gw := claimlessGateway(t)
			h := newHarness(t)
			before := h.seedConfig(gw.URL(), "")
			t.Setenv(emma.EnvProjectID, tt.project)
			h.env[emma.EnvProjectID] = tt.project
			h.pinGroupEnv(t, tt.group)

			r := h.run(loginArgs(append(tt.args, "-o", "json")...)...)

			if n := gw.ProjectCalls(); n != tt.reads {
				t.Errorf("%d project reads, want %d", n, tt.reads)
			}
			if tt.refusal != "" {
				if r.code != exitcode.Usage || !strings.Contains(r.err, tt.refusal) || !strings.Contains(r.err, "--project-group") {
					t.Errorf("%d %s, want exit %d with %q and the flag", r.code, r.err, exitcode.Usage, tt.refusal)
				}
				h.assertNothingSaved(r, before)
				return
			}
			if r.code != exitcode.OK {
				t.Fatalf("%d %s", r.code, r.err)
			}
			if m := decode(t, r.out); m["projectId"] != project || m["projectGroupId"] != group {
				t.Errorf("identity %v", m)
			}
			if ctx := h.config().Context("dev"); ctx.Project != tt.savedProject || ctx.ProjectGroup != tt.savedGroup {
				t.Errorf("saved %+v, want project %q and group %q", ctx, tt.savedProject, tt.savedGroup)
			}
		})
	}
}

// TestLogin_ProjectOfAnotherKey: the project a token names wins over the
// flag, so a flag that names another one fails instead of being ignored.
func TestLogin_ProjectOfAnotherKey(t *testing.T) {
	gw := testutil.NewGateway(t)
	h := newHarness(t)
	before := h.seedConfig(gw.URL(), "")
	other, own := uuid.NewString(), gw.ProjectID.String()
	r := h.run(loginArgs("--project", other)...)
	if r.code != exitcode.Usage || !strings.Contains(r.err, "--project "+other) || !strings.Contains(r.err, own) {
		t.Errorf("%d %s", r.code, r.err)
	}
	h.assertNothingSaved(r, before)
	if r := h.run(loginArgs("--project", own)...); r.code != 0 || h.config().Context("dev").Project != own {
		t.Errorf("its own project: %d %s", r.code, r.err)
	}
}

// TestLogin_ProjectDoesNotOutliveLogin: a project the context had, even a
// malformed one, is neither checked nor kept by a login without the flag.
func TestLogin_ProjectDoesNotOutliveLogin(t *testing.T) {
	gw := testutil.NewGateway(t)
	for _, saved := range []string{uuid.NewString(), "nope"} {
		h := newHarness(t)
		body := h.seedConfig(gw.URL(), "") + "    project: " + saved + "\n"
		if err := os.WriteFile(h.cfgPath, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if r := h.run(loginArgs()...); r.code != 0 || h.config().Context("dev").Project != "" {
			t.Errorf("%s: %d %s, saved %+v", saved, r.code, r.err, h.config().Context("dev"))
		}
	}
}

// TestLogin_WarnsOfAnotherEnvProject: later commands let the variable win over
// the project login checked, so login says when the two differ. A token that
// names its project ignores another one, but a malformed value fails it too.
func TestLogin_WarnsOfAnotherEnvProject(t *testing.T) {
	other := uuid.NewString()
	claimless, own := claimlessGateway, testutil.NewGateway
	fails := "later commands fail until " + emma.EnvProjectID
	for _, c := range []struct {
		name, env, warns string
		gateway          func(testing.TB) *testutil.Gateway
	}{
		{"unset", "", "", claimless},
		{"the same", testutil.ProjectID.String(), "", claimless},
		{"another", other, "later commands use " + emma.EnvProjectID, claimless},
		{"not a UUID", "nope", fails, claimless},
		{"another, for an app with its own project", other, "", own},
		{"not a UUID, for an app with its own project", "nope", fails, own},
		{"the nil UUID, for an app with its own project", uuid.Nil.String(), fails, own},
	} {
		t.Run(c.name, func(t *testing.T) {
			gw := c.gateway(t)
			h := newHarness(t)
			t.Setenv(emma.EnvProjectID, c.env)
			h.env[emma.EnvProjectID] = c.env
			r := h.run(loginArgs("--api-url", gw.URL(), "--project", gw.ProjectID.String(), "--project-group", gw.ProjectGroupID.String())...)
			if r.code != 0 || strings.Contains(r.err, "Warning:") != (c.warns != "") || !strings.Contains(r.err, c.warns) {
				t.Errorf("%d %s, want warning %q", r.code, r.err, c.warns)
			}
		})
	}
}

// TestContextProject: a key without a project acts in the context's project,
// and EMMA_PROJECT_ID wins over it.
func TestContextProject(t *testing.T) {
	gw := claimlessGateway(t)
	h := newHarness(t)
	project, group := gw.ProjectID.String(), gw.ProjectGroupID.String()
	if r := h.run(loginArgs("--api-url", gw.URL(), "--project", project, "--project-group", group)...); r.code != 0 {
		t.Fatalf("%d %s", r.code, r.err)
	}
	path := "{scope}/orders/" + testutil.OperateOrderID
	gw.On("GET", path, testutil.Reply(200, "order-operate-completed.json"))
	if r := h.run("order", "get", testutil.OperateOrderID); r.code != 0 || len(gw.Requests("GET", path)) != 1 {
		t.Errorf("order get in the context's project: %d %s", r.code, r.err)
	}
	other := uuid.NewString()
	h.env[emma.EnvProjectID] = other
	if m := decode(t, h.run("whoami", "-o", "json").out); m["projectId"] != other || m["permissionLevel"] != "" {
		t.Errorf("env project: %v", m)
	}
	delete(h.env, emma.EnvProjectID)
	if r := h.run("config", "set", "project", other); r.code != 0 {
		t.Fatalf("%d %s", r.code, r.err)
	}
	if m := decode(t, h.run("whoami", "-o", "json").out); m["projectId"] != other {
		t.Errorf("switched project: %v", m)
	}
}

// claimlessGateway issues the token of an app granted several projects or the
// whole company: it names the company and no project or level.
func claimlessGateway(t testing.TB) *testutil.Gateway {
	gw := testutil.NewGateway(t)
	gw.IssueToken(testutil.JWT(map[string]any{"companyGlobalId": gw.CompanyID.String()}))
	return gw
}

// TestMalformedEnvProject: a project that is not a UUID fails a command before
// any request, also for a key whose token names its project.
func TestMalformedEnvProject(t *testing.T) {
	gw := testutil.NewGateway(t)
	h := newHarness(t)
	h.seedConfig(gw.URL(), "")
	t.Setenv(emma.EnvProjectID, "nope")
	r := h.run("whoami")
	if r.code != exitcode.Usage || !strings.Contains(r.err, emma.EnvProjectID) || len(gw.UserAgents()) != 0 {
		t.Errorf("%d %s, %d requests", r.code, r.err, len(gw.UserAgents()))
	}
}

// TestTokenWithoutProject_LaterCommand: any command that needs the project
// names the CLI's settings, not only login.
func TestTokenWithoutProject_LaterCommand(t *testing.T) {
	gw := claimlessGateway(t)
	h := newHarness(t)
	h.seedConfig(gw.URL(), gw.ProjectGroupID.String())
	t.Setenv(emma.EnvProjectID, "")
	h.env[emma.EnvClientID], h.env[emma.EnvClientSecret] = testutil.ClientID, testutil.ClientSecret
	r := h.run("whoami")
	for _, hint := range []string{
		"--project at login", "`emma config set project UUID` after it", emma.EnvProjectID,
		"--project-group at login", "`emma config set project-group UUID` after it", emma.EnvProjectGroupID,
	} {
		if r.code != exitcode.Usage || !strings.Contains(r.err, hint) {
			t.Errorf("%d %s, want exit %d with %q", r.code, r.err, exitcode.Usage, hint)
		}
	}
}
