package cli

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
