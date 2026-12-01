package completion

import (
	"errors"
	"slices"
	"testing"

	"github.com/spf13/cobra"

	"github.com/emma-community/emma-cli-v3/internal/config"
)

func TestContextNames(t *testing.T) {
	cfg := &config.Config{Contexts: []config.Context{
		{Name: "dev", Contour: "dev"},
		{Name: "dev-local", APIURL: "http://localhost:8080/external"},
		{Name: "prod", Contour: "prod"},
	}}
	fn := ContextNames(func() (*config.Config, error) { return cfg, nil }, 1)
	got, dir := fn(nil, nil, "de")
	want := []cobra.Completion{"dev\tdev", "dev-local\thttp://localhost:8080/external"}
	if !slices.Equal(got, want) || dir != cobra.ShellCompDirectiveNoFileComp {
		t.Errorf("got %v %v", got, dir)
	}
	if got, _ := fn(nil, []string{"dev"}, ""); got != nil {
		t.Errorf("past max args: %v", got)
	}
	if got, _ := ContextNames(func() (*config.Config, error) { return cfg, nil }, -1)(nil, []string{"a", "b"}, "p"); len(got) != 1 {
		t.Errorf("no limit: %v", got)
	}
	failing := ContextNames(func() (*config.Config, error) { return nil, errors.New("bad") }, -1)
	if got, _ := failing(nil, nil, ""); got != nil {
		t.Errorf("load error: %v", got)
	}
}

func TestStatic(t *testing.T) {
	if got, _ := Formats(nil, nil, ""); !slices.Equal(got, []cobra.Completion{"table", "json", "yaml", "name"}) {
		t.Errorf("formats %v", got)
	}
	if got, _ := Contours(nil, nil, ""); !slices.Equal(got, []cobra.Completion{"dev", "staging", "prod"}) {
		t.Errorf("contours %v", got)
	}
}
