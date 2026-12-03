// Package config reads and writes the emma CLI v3 config file and resolves
// the settings a command runs with.
//
// The file is ~/.emma/v3/config.yaml (mode 0600, its directory 0700), apart
// from the v2 CLI's ~/.emma/config.yaml. It holds named contexts and the
// current one:
//
//	current-context: dev
//	contexts:
//	  - name: dev
//	    contour: dev
//	    client-id: …
//	    client-secret: …
//	    project-group: …   # optional, skips the group lookup
//	    api-url: …         # optional, overrides the contour
//
// The environment wins over the file, field by field, with the SDK's
// variable names: EMMA_CLIENT_ID, EMMA_CLIENT_SECRET, EMMA_API_URL and
// EMMA_PROJECT_GROUP_ID (see [Resolve]).
package config

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"go.yaml.in/yaml/v3"
)

// EnvConfig names an alternative config file; the --config flag wins over it.
const EnvConfig = "EMMA_CONFIG"

// Contours an emma context may name, as the SDK's WithContour accepts them.
var Contours = []string{"dev", "staging", "prod"}

// Config is the content of the config file.
type Config struct {
	CurrentContext string    `yaml:"current-context" json:"current-context"`
	Contexts       []Context `yaml:"contexts" json:"contexts"`
}

// Context is one named set of credentials and the environment they belong to.
type Context struct {
	Name         string `yaml:"name" json:"name"`
	Contour      string `yaml:"contour,omitempty" json:"contour,omitempty"`
	APIURL       string `yaml:"api-url,omitempty" json:"api-url,omitempty"`
	ClientID     string `yaml:"client-id" json:"client-id"`
	ClientSecret string `yaml:"client-secret" json:"client-secret"`
	ProjectGroup string `yaml:"project-group,omitempty" json:"project-group,omitempty"`
}

// ValidContour reports whether c is one of [Contours].
func ValidContour(c string) bool {
	for _, v := range Contours {
		if v == c {
			return true
		}
	}
	return false
}

// Path returns the config file to use: flag when set, else $EMMA_CONFIG,
// else ~/.emma/v3/config.yaml.
func Path(flag string, getenv func(string) string) string {
	if flag != "" {
		return flag
	}
	if p := getenv(EnvConfig); p != "" {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(".emma", "v3", "config.yaml")
	}
	return filepath.Join(home, ".emma", "v3", "config.yaml")
}

// Load reads the config at path; a missing file is an empty config.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path) //nolint:gosec // the path is the user's own config file
	if errors.Is(err, fs.ErrNotExist) {
		return &Config{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading config: %w", err)
	}
	var cfg Config
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parsing config %s: %w", path, err)
	}
	return &cfg, nil
}

// Save writes cfg to path atomically with mode 0600, creating its directory
// with mode 0700 when it does not exist.
func Save(cfg *Config, path string) error { return SaveWith(cfg, path, os.Stderr) }

// SaveWith is Save, writing its warnings (a config directory that others can
// write to) to warn.
func SaveWith(cfg *Config, path string, warn io.Writer) error {
	_ = warn
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("creating config directory: %w", err)
	}
	data, err := yaml.Marshal(cfg)
	if err != nil {
		return fmt.Errorf("encoding config: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".config-*.yaml") // created 0600
	if err != nil {
		return fmt.Errorf("writing config: %w", err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("writing config: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("writing config: %w", err)
	}
	if err := os.Chmod(tmp.Name(), 0o600); err != nil {
		return fmt.Errorf("writing config: %w", err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("saving config: %w", err)
	}
	return nil
}

// Context returns the context called name, or nil.
func (c *Config) Context(name string) *Context {
	for i := range c.Contexts {
		if c.Contexts[i].Name == name {
			return &c.Contexts[i]
		}
	}
	return nil
}

// SetContext adds ctx, or replaces the context of the same name.
func (c *Config) SetContext(ctx Context) {
	if existing := c.Context(ctx.Name); existing != nil {
		*existing = ctx
		return
	}
	c.Contexts = append(c.Contexts, ctx)
}

// Redacted is the context with its client secret replaced by "REDACTED", for
// display.
func (c Context) Redacted() Context {
	if c.ClientSecret != "" {
		c.ClientSecret = "REDACTED"
	}
	return c
}

// Redacted is a copy of the config with every client secret redacted.
func (c *Config) Redacted() Config {
	out := Config{CurrentContext: c.CurrentContext, Contexts: make([]Context, 0, len(c.Contexts))}
	for _, ctx := range c.Contexts {
		out.Contexts = append(out.Contexts, ctx.Redacted())
	}
	return out
}

// DeleteContext removes the context called name and reports whether it
// existed. Deleting the current context leaves no current context.
func (c *Config) DeleteContext(name string) bool {
	kept := c.Contexts[:0]
	found := false
	for _, ctx := range c.Contexts {
		if ctx.Name == name {
			found = true
			continue
		}
		kept = append(kept, ctx)
	}
	c.Contexts = kept
	if c.CurrentContext == name {
		c.CurrentContext = ""
	}
	return found
}
