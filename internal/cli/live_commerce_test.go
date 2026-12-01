//go:build live

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	emma "github.com/emma-community/emma-go-sdk-v3"

	"github.com/emma-community/emma-cli-v3/internal/cmdutil"
)

// The commerce live suite reads the catalogue and checks a plan built from
// `product template network` on dev; neither saves anything. With
// EMMA_LIVE_ORDER=1 it also applies that plan for real (network is free)
// and deletes the network through the SDK afterwards.

// liveCommerceEnv is the CLI environment for the dev app: credentials from
// the env file, a throwaway config path.
func liveCommerceEnv(t *testing.T) (file, env map[string]string) {
	t.Helper()
	file = liveEnv(t)
	return file, map[string]string{
		"EMMA_CONFIG":        filepath.Join(t.TempDir(), "config.yaml"),
		"EMMA_API_URL":       strings.TrimRight(file["EMMA_API_BASE"], "/") + "/external",
		"EMMA_CLIENT_ID":     file["EMMA_CLIENT_ID"],
		"EMMA_CLIENT_SECRET": file["EMMA_CLIENT_SECRET"],
	}
}

// liveRunFor runs the CLI with a deadline of d, logging its exit code and
// duration.
func liveRunFor(t *testing.T, d time.Duration, env map[string]string, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	var out, errBuf bytes.Buffer
	streams := &cmdutil.IOStreams{In: strings.NewReader(""), Out: &out, Err: &errBuf, InTTY: func() bool { return false }}
	start := time.Now()
	code = Run(ctx, args, streams, func(k string) string { return env[k] })
	t.Logf("emma %s: exit %d in %s", strings.Join(args[:min(2, len(args))], " "), code, time.Since(start).Round(time.Millisecond))
	return out.String(), errBuf.String(), code
}

func mustJSON(t *testing.T, s string, v any) {
	t.Helper()
	if err := json.Unmarshal([]byte(s), v); err != nil {
		t.Fatalf("not JSON: %v\n%.500s", err, s)
	}
}

// TestLive_ProductAndPlanReads runs the read-only commands with -o json.
func TestLive_ProductAndPlanReads(t *testing.T) {
	_, env := liveCommerceEnv(t)

	out, errOut, code := liveRunFor(t, time.Minute, env, "product", "list", "--size", "100", "-o", "json")
	if code != 0 {
		t.Fatalf("product list: exit %d: %s", code, errOut)
	}
	var products struct {
		Items []emma.Product `json:"items"`
		Total int64          `json:"total"`
	}
	mustJSON(t, out, &products)
	found := false
	for _, p := range products.Items {
		found = found || p.ProductKey == "network"
	}
	if !found {
		t.Fatal("product list: no network")
	}
	t.Logf("product list: %d of %d", len(products.Items), products.Total)

	out, errOut, code = liveRunFor(t, time.Minute, env, "product", "get", "network", "-o", "json")
	if code != 0 {
		t.Fatalf("product get: exit %d: %s", code, errOut)
	}
	var d emma.ProductDetail
	mustJSON(t, out, &d)
	t.Logf("product get: %d attributes", len(d.Attributes))

	out, errOut, code = liveRunFor(t, time.Minute, env, "product", "schema", "network", "-o", "json")
	if code != 0 {
		t.Fatalf("product schema: exit %d: %s", code, errOut)
	}
	var schema struct {
		Required   []string       `json:"required"`
		Properties map[string]any `json:"properties"`
	}
	mustJSON(t, out, &schema)
	if len(schema.Properties) != len(d.Attributes) {
		t.Errorf("schema: %d properties for %d attributes", len(schema.Properties), len(d.Attributes))
	}
	t.Logf("product schema: required %v", schema.Required)

	out, errOut, code = liveRunFor(t, time.Minute, env, "product", "shapes", "virtual-machine", "-a", "cpuCount", "-a", "ramSizeMb", "--size", "5", "-o", "json")
	if code != 0 {
		t.Fatalf("product shapes: exit %d: %s", code, errOut)
	}
	var shapes struct {
		Items []emma.Combination `json:"items"`
		Total int64              `json:"total"`
	}
	mustJSON(t, out, &shapes)
	t.Logf("product shapes (virtual-machine): %d of %d", len(shapes.Items), shapes.Total)

	out, errOut, code = liveRunFor(t, time.Minute, env, "plan", "list", "--size", "5", "-o", "json")
	if code != 0 {
		t.Fatalf("plan list: exit %d: %s", code, errOut)
	}
	var plans struct {
		Items []emma.PlanSummary `json:"items"`
		Total int64              `json:"total"`
	}
	mustJSON(t, out, &plans)
	t.Logf("plan list: %d of %d", len(plans.Items), plans.Total)
}

// writeTemplate prints `product template network` in format f and saves it.
func writeTemplate(t *testing.T, env map[string]string, name, f string) string {
	t.Helper()
	out, errOut, code := liveRunFor(t, time.Minute, env, "product", "template", "network", "--name", name, "-o", f)
	if code != 0 {
		t.Fatalf("product template -o %s: exit %d: %s", f, code, errOut)
	}
	path := filepath.Join(t.TempDir(), "network."+f)
	if err := os.WriteFile(path, []byte(out), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestLive_TemplateThenCheck is the ticket's done-when: on dev, the file
// `product template network` prints is one `plan check` accepts. Saves
// nothing.
func TestLive_TemplateThenCheck(t *testing.T) {
	_, env := liveCommerceEnv(t)
	name := "cli-live-check-" + time.Now().UTC().Format("150405")
	for _, f := range []string{"table", "yaml", "json"} {
		path := writeTemplate(t, env, name, f)
		out, errOut, code := liveRunFor(t, time.Minute, env, "plan", "check", "-f", path, "-o", "json")
		if code != 0 {
			t.Fatalf("plan check of the -o %s template: exit %d: %s", f, code, errOut)
		}
		var chk emma.PlanCheck
		mustJSON(t, out, &chk)
		if chk.Name != name {
			t.Errorf("plan check: name %q", chk.Name)
		}
		t.Logf("plan check (-o %s template): executable=%v, %d blockers, %d open attributes", f, chk.IsExecutable, len(chk.Blockers), len(chk.OpenAttributes))
		if !chk.IsExecutable {
			t.Errorf("the template's plan is not orderable: %+v", chk.Blockers)
		}
	}
	// --dry-run is the same check.
	path := writeTemplate(t, env, name, "yaml")
	if _, errOut, code := liveRunFor(t, time.Minute, env, "apply", "-f", path, "--dry-run", "--set", "description=cli live dry run"); code != 0 {
		t.Fatalf("apply --dry-run: exit %d: %s", code, errOut)
	}
}

// TestLive_ApplyNetwork orders a free network from the template with
// `apply --yes --wait`, only with EMMA_LIVE_ORDER=1, and deletes it with the
// SDK afterwards (the CLI has no instance delete before B9), even when a
// step fails; then checks that nothing the test created remains.
func TestLive_ApplyNetwork(t *testing.T) {
	if os.Getenv("EMMA_LIVE_ORDER") != "1" {
		t.Skip("set EMMA_LIVE_ORDER=1 to place a real order")
	}
	file, env := liveCommerceEnv(t)
	c, err := emma.New(context.Background(),
		emma.WithBaseURL(env["EMMA_API_URL"]), emma.WithCredentials(file["EMMA_CLIENT_ID"], file["EMMA_CLIENT_SECRET"]))
	if err != nil {
		t.Fatal(err)
	}
	name := "cli-live-apply-" + time.Now().UTC().Format("150405")
	var res OrderResult
	t.Cleanup(func() { cleanupNetworks(t, c, res, name) })

	path := writeTemplate(t, env, name, "yaml")
	out, errOut, code := liveRunFor(t, 20*time.Minute, env, "apply", "-f", path, "--set", "products[0].attributes.description=emma-cli-v3 B8 live apply",
		"--yes", "--wait", "--timeout", "15m", "-o", "json")
	if out != "" {
		mustJSON(t, out, &res)
	}
	if code != 0 {
		t.Fatalf("apply: exit %d: %s", code, errOut)
	}
	if res.Plan == nil || res.Order == nil || res.Progress == nil {
		t.Fatalf("apply -o json: %+v", res)
	}
	t.Logf("apply: plan %s, order %s, status %s", short(res.Plan.PlanId), short(res.Order.OrderId), res.Progress.Status)
}

// cleanupNetworks deletes the networks the test's order created (by order
// id or name), waits for each delete, and checks that none remains.
func cleanupNetworks(t *testing.T, c *emma.Client, res OrderResult, name string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	var orderID uuid.UUID
	if res.Order != nil {
		orderID = res.Order.OrderId
	}
	for _, id := range liveNetworks(ctx, t, c, orderID, name) {
		o, err := c.Instances().Do(ctx, id, emma.ActionDelete)
		if errors.Is(err, emma.ErrInstanceGone) {
			continue
		}
		if err != nil {
			t.Errorf("cleanup: delete %s: %v", short(id), err)
			continue
		}
		st, err := c.Orders().Wait(ctx, o.OrderId, emma.WaitOptions{Interval: 3 * time.Second, MaxInterval: 15 * time.Second})
		if err != nil {
			t.Errorf("cleanup: wait for delete order %s: %v", short(o.OrderId), err)
			continue
		}
		t.Logf("cleanup: deleted %s (order %s %s)", short(id), short(o.OrderId), st.Status)
	}
	if res.Plan != nil {
		if err := c.Plans().Delete(ctx, res.Plan.PlanId); err != nil && !errors.Is(err, emma.ErrPlanGone) {
			t.Errorf("cleanup: plan %s: %v", short(res.Plan.PlanId), err)
		}
	}
	if left := liveNetworks(ctx, t, c, orderID, name); len(left) > 0 {
		t.Errorf("cleanup: %d network(s) of the test remain", len(left))
	} else {
		t.Log("teardown confirmed: no network of the test remains")
	}
}

func liveNetworks(ctx context.Context, t *testing.T, c *emma.Client, orderID uuid.UUID, name string) []uuid.UUID {
	t.Helper()
	var ids []uuid.UUID
	for inst, err := range c.Instances().All(ctx, emma.InstanceFilter{ProductKeys: []string{"network"}}) {
		if err != nil {
			t.Error("instances list:", err)
			return ids
		}
		byOrder := orderID != uuid.Nil && inst.OrderId != nil && *inst.OrderId == orderID
		byName := false
		for _, a := range deref(inst.Attributes) {
			if s, ok := a.Value.(string); ok && a.AttributeKey == "name" && s == name {
				byName = true
			}
		}
		if byOrder || byName {
			ids = append(ids, inst.ProductInstanceId)
		}
	}
	return ids
}

func short(id uuid.UUID) string { return id.String()[:8] }
