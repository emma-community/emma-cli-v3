//go:build live

package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/emma-community/emma-cli-v3/internal/cmdutil"
)

// The live suite runs against dev with `make live`. It is read-only: it
// issues tokens and reads the app's scope, and writes only a temp config.
//
// liveEnvFile holds a dev service app's credentials and expected scope, as
// KEY=VALUE lines, the same file the SDK's live suite reads: EMMA_API_BASE
// (gateway origin, no /external), EMMA_CLIENT_ID, EMMA_CLIENT_SECRET,
// EMMA_COMPANY_GLOBAL_ID, EMMA_PROJECT_GLOBAL_ID.
const liveEnvFile = ".emma/dev-sdk-cli.env"

func liveEnv(t *testing.T) map[string]string {
	t.Helper()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home directory")
	}
	f, err := os.Open(filepath.Join(home, liveEnvFile)) //nolint:gosec // the live env file in the home directory
	if err != nil {
		t.Skipf("no ~/%s", liveEnvFile)
	}
	defer func() { _ = f.Close() }()
	env := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(sc.Text()), "export "))
		k, v, ok := strings.Cut(line, "=")
		if !ok || strings.HasPrefix(line, "#") {
			continue
		}
		env[k] = strings.Trim(v, `"'`)
	}
	for _, k := range []string{"EMMA_API_BASE", "EMMA_CLIENT_ID", "EMMA_CLIENT_SECRET", "EMMA_COMPANY_GLOBAL_ID", "EMMA_PROJECT_GLOBAL_ID"} {
		if env[k] == "" {
			t.Fatalf("~/%s lacks %s", liveEnvFile, k)
		}
	}
	return env
}

// liveRun runs the CLI with env as its whole environment.
func liveRun(t *testing.T, env map[string]string, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var out, errBuf bytes.Buffer
	streams := &cmdutil.IOStreams{In: strings.NewReader(""), Out: &out, Err: &errBuf, InTTY: func() bool { return false }}
	code = Run(ctx, args, streams, func(k string) string { return env[k] })
	return out.String(), errBuf.String(), code
}

func checkIdentity(t *testing.T, env map[string]string, stdout string) {
	t.Helper()
	var id Identity
	if err := json.Unmarshal([]byte(stdout), &id); err != nil {
		t.Fatalf("whoami -o json: %v", err)
	}
	if id.CompanyID != uuid.MustParse(env["EMMA_COMPANY_GLOBAL_ID"]) {
		t.Error("company does not match the env file")
	}
	if id.ProjectID != uuid.MustParse(env["EMMA_PROJECT_GLOBAL_ID"]) {
		t.Error("project does not match the env file")
	}
	if id.ProjectGroupID == uuid.Nil {
		t.Error("no project group resolved")
	}
	if id.PermissionLevel == "" {
		t.Error("no permission level")
	}
	t.Logf("whoami: permission level %s, group found", id.PermissionLevel)
}

// TestLive_WhoamiFromEnv runs `emma whoami -o json` with credentials from
// the environment only.
func TestLive_WhoamiFromEnv(t *testing.T) {
	file := liveEnv(t)
	env := map[string]string{
		"EMMA_CONFIG":        filepath.Join(t.TempDir(), "config.yaml"),
		"EMMA_API_URL":       strings.TrimRight(file["EMMA_API_BASE"], "/") + "/external",
		"EMMA_CLIENT_ID":     file["EMMA_CLIENT_ID"],
		"EMMA_CLIENT_SECRET": file["EMMA_CLIENT_SECRET"],
	}
	out, errOut, code := liveRun(t, env, "whoami", "-o", "json")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	checkIdentity(t, file, out)
}

// TestLive_LoginThenWhoami saves a context with the secret on stdin, then
// runs whoami from the config file alone.
func TestLive_LoginThenWhoami(t *testing.T) {
	file := liveEnv(t)
	cfg := filepath.Join(t.TempDir(), "v3", "config.yaml")
	apiURL := strings.TrimRight(file["EMMA_API_BASE"], "/") + "/external"

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var out, errBuf bytes.Buffer
	streams := &cmdutil.IOStreams{
		In: strings.NewReader(file["EMMA_CLIENT_SECRET"] + "\n"), Out: &out, Err: &errBuf,
		InTTY: func() bool { return false },
	}
	code := Run(ctx, []string{"--config", cfg, "--context", "dev", "-o", "json", "auth", "login",
		"--api-url", apiURL, "--client-id", file["EMMA_CLIENT_ID"], "--client-secret-stdin"}, streams, func(string) string { return "" })
	if code != 0 {
		t.Fatalf("login exit %d: %s", code, errBuf.String())
	}
	checkIdentity(t, file, out.String())

	stdout, errOut, code := liveRun(t, map[string]string{}, "--config", cfg, "whoami", "-o", "json")
	if code != 0 {
		t.Fatalf("whoami exit %d: %s", code, errOut)
	}
	checkIdentity(t, file, stdout)
}

// TestLive_BadSecret checks that dev refuses wrong credentials with exit 6.
func TestLive_BadSecret(t *testing.T) {
	file := liveEnv(t)
	env := map[string]string{
		"EMMA_CONFIG":        filepath.Join(t.TempDir(), "config.yaml"),
		"EMMA_API_URL":       strings.TrimRight(file["EMMA_API_BASE"], "/") + "/external",
		"EMMA_CLIENT_ID":     file["EMMA_CLIENT_ID"],
		"EMMA_CLIENT_SECRET": "not-the-secret",
	}
	_, errOut, code := liveRun(t, env, "whoami", "-o", "json")
	if code != 6 {
		t.Fatalf("exit %d, want 6: %s", code, errOut)
	}
}
