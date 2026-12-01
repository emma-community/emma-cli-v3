//go:build live

package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"

	emma "github.com/emma-community/emma-go-sdk-v3"
)

// TestLive_OrderInstancePresetReads runs the read-only B9 commands with
// -o json: order list, get and changes, instance list, preset list and get.
func TestLive_OrderInstancePresetReads(t *testing.T) {
	_, env := liveCommerceEnv(t)

	out, errOut, code := liveRunFor(t, time.Minute, env, "order", "list", "--size", "5", "-o", "json")
	if code != 0 {
		t.Fatalf("order list: exit %d: %s", code, errOut)
	}
	var orders struct {
		Items []emma.OrderSummary `json:"items"`
		Total int64               `json:"total"`
	}
	mustJSON(t, out, &orders)
	t.Logf("order list: %d of %d", len(orders.Items), orders.Total)
	if len(orders.Items) > 0 {
		id := orders.Items[0].OrderId.String()
		out, errOut, code = liveRunFor(t, time.Minute, env, "order", "get", id, "-o", "json")
		if code != 0 {
			t.Fatalf("order get: exit %d: %s", code, errOut)
		}
		var p emma.OrderProgress
		mustJSON(t, out, &p)
		t.Logf("order get: %s %s %s", short(p.OrderId), p.Status, p.Stage)
		out, errOut, code = liveRunFor(t, time.Minute, env, "order", "changes", id, "-o", "json")
		if code != 0 {
			t.Fatalf("order changes: exit %d: %s", code, errOut)
		}
		var ch emma.OrderChanges
		mustJSON(t, out, &ch)
		t.Logf("order changes: %s, %d instances, %d steps", ch.Status, len(ch.ProductInstances), len(ch.Steps))
	}

	out, errOut, code = liveRunFor(t, time.Minute, env, "instance", "list", "--size", "50", "-o", "json")
	if code != 0 {
		t.Fatalf("instance list: exit %d: %s", code, errOut)
	}
	var instances struct {
		Items []emma.Instance `json:"items"`
		Total int64           `json:"total"`
	}
	mustJSON(t, out, &instances)
	t.Logf("instance list: %d of %d", len(instances.Items), instances.Total)

	out, errOut, code = liveRunFor(t, time.Minute, env, "preset", "list", "--size", "5", "-o", "json")
	if code != 0 {
		t.Fatalf("preset list: exit %d: %s", code, errOut)
	}
	var presets struct {
		Items []emma.Preset `json:"items"`
		Total int64         `json:"total"`
	}
	mustJSON(t, out, &presets)
	t.Logf("preset list: %d of %d", len(presets.Items), presets.Total)
	if len(presets.Items) > 0 {
		out, errOut, code = liveRunFor(t, time.Minute, env, "preset", "get", presets.Items[0].PresetId.String(), "-o", "json")
		if code != 0 {
			t.Fatalf("preset get: exit %d: %s", code, errOut)
		}
		var p emma.Preset
		mustJSON(t, out, &p)
		t.Logf("preset get: %s %s v%d", short(p.PresetId), p.PresetType, p.VersionNo)
	}
}

// TestLive_PresetCreateDelete creates a throwaway ORDER_TEMPLATE preset of
// one network line with `preset create`, reads it with `preset get` and
// deletes it with `preset delete --yes`, only with EMMA_LIVE_PRESET=1. The
// SDK deletes it if a step fails, then checks that no undeleted preset with
// its key remains.
func TestLive_PresetCreateDelete(t *testing.T) {
	if os.Getenv("EMMA_LIVE_PRESET") != "1" {
		t.Skip("set EMMA_LIVE_PRESET=1 to create and delete a preset")
	}
	file, env := liveCommerceEnv(t)
	c, err := emma.New(context.Background(),
		emma.WithBaseURL(env["EMMA_API_URL"]), emma.WithCredentials(file["EMMA_CLIENT_ID"], file["EMMA_CLIENT_SECRET"]))
	if err != nil {
		t.Fatal(err)
	}
	out, errOut, code := liveRunFor(t, time.Minute, env, "product", "get", "network", "-o", "json")
	if code != 0 {
		t.Fatalf("product get: exit %d: %s", code, errOut)
	}
	var network emma.ProductDetail
	mustJSON(t, out, &network)
	if network.ProductId == nil {
		t.Fatal("product get: network has no productId")
	}
	key := "cli-live-preset-" + time.Now().UTC().Format("20060102-150405")
	path := filepath.Join(t.TempDir(), "preset.yaml")
	doc := fmt.Sprintf(`presetKey: %s
presetType: ORDER_TEMPLATE
name: %s
description: emma-cli-v3 B9 live round trip; safe to delete
savedPrompt: null
definition:
  products:
    - productKey: network
      scopeType: project
      productId: %s
      nodeVersionIds: [%s]
`, key, key, network.ProductId, network.NodeVersionId)
	if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}

	out, errOut, code = liveRunFor(t, time.Minute, env, "preset", "create", "-f", path, "-o", "json")
	if code != 0 {
		t.Fatalf("preset create: exit %d: %s", code, errOut)
	}
	var p emma.Preset
	mustJSON(t, out, &p)
	deleted := false
	t.Cleanup(func() { cleanupPreset(t, c, p.PresetId, key, deleted) })
	t.Logf("preset create: %s %s v%d %s", short(p.PresetId), p.PresetType, p.VersionNo, p.VersionStatus)

	out, errOut, code = liveRunFor(t, time.Minute, env, "preset", "get", p.PresetId.String(), "-o", "json")
	if code != 0 {
		t.Fatalf("preset get: exit %d: %s", code, errOut)
	}
	var got emma.Preset
	mustJSON(t, out, &got)
	if got.PresetKey != key {
		t.Errorf("preset get: key %q", got.PresetKey)
	}

	if _, errOut, code = liveRunFor(t, time.Minute, env, "preset", "delete", p.PresetId.String(), "--yes", "-o", "json"); code != 0 {
		t.Fatalf("preset delete: exit %d: %s", code, errOut)
	}
	deleted = true
}

func cleanupPreset(t *testing.T, c *emma.Client, id uuid.UUID, key string, deleted bool) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if !deleted {
		if err := c.Presets().Delete(ctx, id); err != nil {
			t.Errorf("cleanup: delete preset %s: %v", short(id), err)
		}
	}
	remain := 0
	for left, err := range c.Presets().All(ctx, emma.PresetFilter{Key: key}) {
		if err != nil {
			t.Error("cleanup: presets list:", err)
			return
		}
		if left.DeletedAt == nil {
			remain++
			t.Errorf("cleanup: preset %s with key %s remains", short(left.PresetId), key)
		}
	}
	if remain == 0 {
		t.Log("teardown confirmed: no undeleted preset with the test's key")
	}
}
