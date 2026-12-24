package config

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func env(kv map[string]string) func(string) string {
	return func(k string) string { return kv[k] }
}

func TestPath(t *testing.T) {
	if got := Path("/x/flag.yaml", env(map[string]string{EnvConfig: "/x/env.yaml"})); got != "/x/flag.yaml" {
		t.Errorf("flag: %s", got)
	}
	if got := Path("", env(map[string]string{EnvConfig: "/x/env.yaml"})); got != "/x/env.yaml" {
		t.Errorf("env: %s", got)
	}
	if got := Path("", env(nil)); !strings.HasSuffix(got, filepath.Join(".emma", "v3", "config.yaml")) {
		t.Errorf("default: %s", got)
	}
}

func TestLoad_Missing(t *testing.T) {
	cfg, err := Load(filepath.Join(t.TempDir(), "none.yaml"))
	if err != nil || cfg.CurrentContext != "" || len(cfg.Contexts) != 0 {
		t.Fatalf("got %+v, %v", cfg, err)
	}
}

func TestLoad_Errors(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.yaml")
	if err := os.WriteFile(bad, []byte("contexts: [:"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(bad); err == nil || !strings.Contains(err.Error(), "parsing config") {
		t.Errorf("bad yaml: %v", err)
	}
	if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "reading config") {
		t.Errorf("directory: %v", err)
	}
}

// A config file with the removed microVM settings still loads; the next save
// drops them.
func TestLoad_RemovedMicroVMKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	old := "current-context: dev\ncontexts:\n  - name: dev\n    contour: dev\n    client-id: id\n    client-secret: s\n" +
		"    microvm-domain: old.example\n    microvm-api-key: old-key\n"
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if ctx := cfg.Context("dev"); ctx == nil || *ctx != (Context{Name: "dev", Contour: "dev", ClientID: "id", ClientSecret: "s"}) {
		t.Errorf("context %+v", ctx)
	}
	if err := Save(cfg, path); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path) //nolint:gosec // the test's own temp file
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(got), "microvm") || !strings.Contains(string(got), "client-secret: s") {
		t.Errorf("saved %s", got)
	}
}

func TestSave_PermsAndRoundTrip(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX modes")
	}
	path := filepath.Join(t.TempDir(), "new", "v3", "config.yaml")
	cfg := &Config{CurrentContext: "dev", Contexts: []Context{{Name: "dev", Contour: "dev", ClientID: "id", ClientSecret: "s"}}}
	if err := Save(cfg, path); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("file mode %v, want 0600", fi.Mode().Perm())
	}
	di, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if di.Mode().Perm() != 0o700 {
		t.Errorf("dir mode %v, want 0700", di.Mode().Perm())
	}
	// A file that was too open is tightened on the next save.
	if err := os.Chmod(path, 0o644); err != nil { //nolint:gosec // the test widens the file on purpose
		t.Fatal(err)
	}
	if err := Save(cfg, path); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Errorf("resaved mode %v", fi.Mode().Perm())
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.CurrentContext != "dev" || len(got.Contexts) != 1 || got.Contexts[0] != cfg.Contexts[0] {
		t.Errorf("round trip: %+v", got)
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	if len(entries) != 1 {
		t.Errorf("temp file left behind: %v", entries)
	}
}

func TestSave_Errors(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Save(&Config{}, filepath.Join(file, "sub", "c.yaml")); err == nil {
		t.Error("save under a file: no error")
	}
	// The target is a non-empty directory: the rename fails.
	target := filepath.Join(dir, "target")
	if err := os.MkdirAll(filepath.Join(target, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := Save(&Config{}, target); err == nil || !strings.Contains(err.Error(), "saving config") {
		t.Errorf("rename onto a directory: %v", err)
	}
	if runtime.GOOS != "windows" {
		ro := filepath.Join(dir, "ro")
		if err := os.Mkdir(ro, 0o500); err != nil {
			t.Fatal(err)
		}
		if err := Save(&Config{}, filepath.Join(ro, "c.yaml")); err == nil || !strings.Contains(err.Error(), "writing config") {
			t.Errorf("read-only dir: %v", err)
		}
	}
}

func TestContexts(t *testing.T) {
	cfg := &Config{}
	cfg.SetContext(Context{Name: "a", ClientID: "1"})
	cfg.SetContext(Context{Name: "b", ClientID: "2"})
	cfg.SetContext(Context{Name: "a", ClientID: "3"})
	if len(cfg.Contexts) != 2 || cfg.Context("a").ClientID != "3" {
		t.Fatalf("set: %+v", cfg.Contexts)
	}
	if cfg.Context("z") != nil {
		t.Error("unknown context found")
	}
	cfg.CurrentContext = "a"
	if !cfg.DeleteContext("a") || cfg.CurrentContext != "" || len(cfg.Contexts) != 1 {
		t.Errorf("delete current: %+v", cfg)
	}
	if cfg.DeleteContext("a") {
		t.Error("deleted twice")
	}
	cfg.CurrentContext = "b"
	cfg.SetContext(Context{Name: "c"})
	if !cfg.DeleteContext("c") || cfg.CurrentContext != "b" {
		t.Errorf("delete other: %+v", cfg)
	}
}

func TestValidContour(t *testing.T) {
	for _, c := range []string{"dev", "staging", "prod"} {
		if !ValidContour(c) {
			t.Errorf("%s invalid", c)
		}
	}
	if ValidContour("qa") {
		t.Error("qa valid")
	}
}

func TestResolve_EnvOverFile(t *testing.T) {
	g1, g2 := uuid.New(), uuid.New()
	cfg := &Config{CurrentContext: "dev", Contexts: []Context{
		{Name: "dev", Contour: "dev", ClientID: "file-id", ClientSecret: "file-secret", ProjectGroup: g1.String()},
		{Name: "other", Contour: "prod", APIURL: "https://gw.example/external", ClientID: "o-id", ClientSecret: "o-secret"},
	}}

	s, err := Resolve(cfg, "", env(nil))
	if err != nil {
		t.Fatal(err)
	}
	want := Settings{Context: "dev", Contour: "dev", ClientID: "file-id", ClientSecret: "file-secret", ProjectGroup: g1}
	if s != want {
		t.Errorf("file only: %+v", s)
	}

	s, err = Resolve(cfg, "", env(map[string]string{
		"EMMA_CLIENT_ID": "env-id", "EMMA_CLIENT_SECRET": "env-secret",
		"EMMA_API_URL": "http://localhost:1/external", "EMMA_PROJECT_GROUP_ID": g2.String(),
	}))
	if err != nil {
		t.Fatal(err)
	}
	want = Settings{Context: "dev", Contour: "dev", APIURL: "http://localhost:1/external", ClientID: "env-id", ClientSecret: "env-secret", ProjectGroup: g2}
	if s != want {
		t.Errorf("env over file: %+v", s)
	}

	// Field by field: only the secret comes from the environment.
	s, _ = Resolve(cfg, "other", env(map[string]string{"EMMA_CLIENT_SECRET": "env-secret"}))
	if s.ClientID != "o-id" || s.ClientSecret != "env-secret" || s.APIURL != "https://gw.example/external" || s.Context != "other" {
		t.Errorf("named context: %+v", s)
	}
}

func TestResolve_NoContext(t *testing.T) {
	s, err := Resolve(&Config{}, "", env(map[string]string{"EMMA_CLIENT_ID": "id"}))
	if err != nil || s.Context != "" || s.ClientID != "id" {
		t.Errorf("env only: %+v %v", s, err)
	}
	if _, err := Resolve(&Config{}, "nope", env(nil)); !errors.Is(err, ErrNoContext) {
		t.Errorf("unknown context: %v", err)
	}
	cfg := &Config{CurrentContext: "gone"}
	if _, err := Resolve(cfg, "", env(nil)); !errors.Is(err, ErrNoContext) {
		t.Errorf("dangling current: %v", err)
	}
}

func TestResolve_Project(t *testing.T) {
	p1, p2 := uuid.New(), uuid.New()
	cfg := &Config{CurrentContext: "dev", Contexts: []Context{{Name: "dev", Project: p1.String()}}}
	if s, err := Resolve(cfg, "", env(nil)); err != nil || s.Project != p1 {
		t.Errorf("file: %+v %v", s, err)
	}
	if s, err := Resolve(cfg, "", env(map[string]string{"EMMA_PROJECT_ID": p2.String()})); err != nil || s.Project != p2 {
		t.Errorf("env over file: %+v %v", s, err)
	}
	if s, _ := Resolve(&Config{}, "", env(nil)); s.Project != uuid.Nil {
		t.Errorf("unset: %+v", s)
	}
	bad := &Config{CurrentContext: "a", Contexts: []Context{{Name: "a", Project: "not-a-uuid"}}}
	if _, err := Resolve(bad, "", env(nil)); err == nil || !strings.Contains(err.Error(), "project:") {
		t.Errorf("file: %v", err)
	}
	if s, err := Resolve(bad, "", env(map[string]string{"EMMA_PROJECT_ID": p2.String()})); err != nil || s.Project != p2 {
		t.Errorf("env over a bad file value: %+v %v", s, err)
	}
	if _, err := Resolve(&Config{}, "", env(map[string]string{"EMMA_PROJECT_ID": uuid.Nil.String()})); err == nil ||
		!strings.Contains(err.Error(), "EMMA_PROJECT_ID") {
		t.Errorf("nil project from env: %v", err)
	}
}

func TestResolve_BadGroup(t *testing.T) {
	cfg := &Config{CurrentContext: "a", Contexts: []Context{{Name: "a", ProjectGroup: "not-a-uuid"}}}
	if _, err := Resolve(cfg, "", env(nil)); err == nil || !strings.Contains(err.Error(), "project-group") {
		t.Errorf("file: %v", err)
	}
	if _, err := Resolve(&Config{}, "", env(map[string]string{"EMMA_PROJECT_GROUP_ID": uuid.Nil.String()})); err == nil {
		t.Error("nil group from env accepted")
	}
}

func TestRedacted(t *testing.T) {
	cfg := &Config{CurrentContext: "a", Contexts: []Context{{Name: "a", ClientSecret: "s"}, {Name: "b"}}}
	r := cfg.Redacted()
	if r.Contexts[0].ClientSecret != "REDACTED" || r.Contexts[1].ClientSecret != "" || r.CurrentContext != "a" {
		t.Errorf("redacted %+v", r)
	}
	if cfg.Contexts[0].ClientSecret != "s" {
		t.Error("original changed")
	}
}

// useHome points the default config directory at a temp home.
func useHome(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission bits only")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	return home
}

func mode(t *testing.T, path string) os.FileMode {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode().Perm()
}

// TestConfig_TightensDefaultDir (C21, ported from
// TestReview_ConfigTightensExistingWidePerms): saving into the default
// directory tightens an existing wide directory and file.
func TestConfig_TightensDefaultDir(t *testing.T) {
	home := useHome(t)
	dir := filepath.Join(home, ".emma", "v3")
	if err := os.MkdirAll(dir, 0o755); err != nil { //nolint:gosec // the wide mode is the test's input
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil { //nolint:gosec // as above
		t.Fatal(err)
	}
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte("contexts: []\n"), 0o644); err != nil { //nolint:gosec // as above
		t.Fatal(err)
	}
	var warn strings.Builder
	if err := SaveWith(&Config{}, Path("", env(nil)), &warn); err != nil {
		t.Fatal(err)
	}
	if got := mode(t, dir); got != 0o700 {
		t.Errorf("dir mode %o, want 700", got)
	}
	if got := mode(t, path); got != 0o600 {
		t.Errorf("file mode %o, want 600", got)
	}
	if warn.Len() != 0 {
		t.Errorf("warning: %s", warn.String())
	}
}

// TestConfig_LeavesCustomParentAlone (C21): the parent of a user-given path
// is never chmodded; a group/other-writable one is warned about.
func TestConfig_LeavesCustomParentAlone(t *testing.T) {
	useHome(t)
	for _, tc := range []struct {
		mode     os.FileMode
		wantWarn bool
	}{{0o755, false}, {0o775, true}} {
		dir := filepath.Join(t.TempDir(), "shared")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, tc.mode); err != nil { //nolint:gosec // the wide mode is the test's input
			t.Fatal(err)
		}
		var warn strings.Builder
		path := filepath.Join(dir, "config.yaml")
		if err := SaveWith(&Config{}, path, &warn); err != nil {
			t.Fatal(err)
		}
		if got := mode(t, dir); got != tc.mode {
			t.Errorf("custom parent mode %o, want %o (never chmodded)", got, tc.mode)
		}
		if got := mode(t, path); got != 0o600 {
			t.Errorf("file mode %o, want 600", got)
		}
		if got := strings.Contains(warn.String(), "writable"); got != tc.wantWarn {
			t.Errorf("mode %o: warning %q, want warning %v", tc.mode, warn.String(), tc.wantWarn)
		}
	}
}
