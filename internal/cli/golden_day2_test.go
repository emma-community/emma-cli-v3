package cli

import (
	"net/http"
	"testing"

	"github.com/emma-community/emma-cli-v3/internal/exitcode"
	"github.com/emma-community/emma-cli-v3/internal/testutil"
)

const (
	orderID   = testutil.OrderID
	vmID      = testutil.VMID
	networkID = testutil.NetworkID
	presetID  = testutil.PresetID
)

func with(base []string, more ...string) []string {
	return append(append([]string{}, base...), more...)
}

// on answers a route in a golden case's setup.
func on(method, path string, h http.HandlerFunc) func(*harness, *testutil.Gateway) {
	return func(_ *harness, gw *testutil.Gateway) { gw.On(method, path, h) }
}

// both runs every setup.
func both(fs ...func(*harness, *testutil.Gateway)) func(*harness, *testutil.Gateway) {
	return func(h *harness, gw *testutil.Gateway) {
		for _, f := range fs {
			f(h, gw)
		}
	}
}

// casesOf runs one setup and exit code for a command line in each format.
func casesOf(name string, code int, args []string, setup func(*harness, *testutil.Gateway), fs ...string) []goldenCase {
	out := formats(name, code, args, fs...)
	for i := range out {
		out[i].setup = setup
	}
	return out
}

func TestGolden_OrderCommands(t *testing.T) {
	failed := on("GET", "{scope}/orders/"+orderID, testutil.Sequence(
		testutil.Reply(200, "order-status-accepted.json"), testutil.Reply(200, "order-status-failed.json")))
	running := on("GET", "{scope}/orders/"+orderID, testutil.Reply(200, "order-status-accepted.json"))
	unavailable := on("GET", "{scope}/orders/"+orderID, testutil.Reply(503, `{"code":"UNAVAILABLE","message":"order fulfilment unavailable"}`))
	gone := on("GET", "{scope}/orders/"+orderID, testutil.Reply(404, `{"code":"NOT_FOUND","message":"Order not found"}`))
	runGolden(t, cases(
		formats("order-list", 0, []string{"order", "list", "--size", "5"}, "table", "json", "yaml", "name"),
		formats("order-list-bad-plan", exitcode.Usage, []string{"order", "list", "--plan", "p1"}, "table"),
		formats("order-get", 0, []string{"order", "get", orderID}, "table", "json", "yaml", "name"),
		formats("order-get-not-uuid", exitcode.Usage, []string{"order", "get", "o-1"}, "table"),
		casesOf("order-get-gone", exitcode.APIRefusal, []string{"order", "get", orderID}, gone, "table", "json"),
		formats("order-changes", 0, []string{"order", "changes", orderID}, "table", "json", "name"),
		formats("order-wait", 0, []string{"order", "wait", orderID}, "table", "json", "name"),
		casesOf("order-wait-failed", exitcode.OrderFailed, []string{"order", "wait", orderID}, failed, "table", "json"),
		casesOf("order-wait-timeout", exitcode.Timeout, []string{"order", "wait", orderID, "--timeout", "40ms"}, running, "table", "json"),
		casesOf("order-wait-unavailable", exitcode.Unknown, []string{"order", "wait", orderID}, unavailable, "table", "json"),
	))
}

func TestGolden_InstanceReads(t *testing.T) {
	gone := on("GET", "{scope}/product-instances/"+vmID, testutil.Reply(404, "instance-gone.json"))
	runGolden(t, cases(
		formats("instance-list", 0, []string{"instance", "list"}, "table", "json", "yaml", "name"),
		formats("instance-get", 0, []string{"instance", "get", vmID}, "table", "json", "yaml", "name"),
		formats("instance-get-network", 0, []string{"instance", "get", networkID}, "table"),
		casesOf("instance-get-gone", exitcode.APIRefusal, []string{"instance", "get", vmID}, gone, "table", "json"),
		formats("instance-operations", 0, []string{"instance", "operations", vmID}, "table", "json", "name"),
		formats("instance-operations-network", 0, []string{"instance", "operations", networkID}, "table"),
	))
}

// TestGolden_InstanceActions covers the day-2 operations, and under --wait
// the order × instance state matrix of OFS #349.
func TestGolden_InstanceActions(t *testing.T) {
	op := "{scope}/orders/" + testutil.OperateOrderID
	vm := "{scope}/product-instances/" + vmID
	reply := testutil.Reply
	// The first read is Do's, before the order; the next ones settle.
	reads := func(fixtures ...string) func(*harness, *testutil.Gateway) {
		hs := make([]http.HandlerFunc, 0, len(fixtures))
		for _, f := range fixtures {
			hs = append(hs, reply(200, f))
		}
		return on("GET", vm, testutil.Sequence(hs...))
	}
	up, down := "instance-vm-on.json", "instance-vm-off.json"
	orderEnds := func(fixture string) func(*harness, *testutil.Gateway) {
		return func(_ *harness, gw *testutil.Gateway) {
			gw.On("GET", op, testutil.Sequence(reply(200, "order-operate-running.json"), reply(200, fixture)))
		}
	}
	completed, failed := orderEnds("order-operate-completed.json"), orderEnds("order-operate-failed.json")
	unreadable := func(_ *harness, gw *testutil.Gateway) {
		gw.On("GET", vm, testutil.Sequence(reply(200, up), reply(500, `{"code":"INTERNAL","message":"inventory down"}`)))
	}
	running := func(_ *harness, gw *testutil.Gateway) { gw.On("GET", op, reply(200, "order-operate-running.json")) }
	unknown := func(_ *harness, gw *testutil.Gateway) {
		gw.On("POST", "{scope}/orders", reply(503, `{"code":"UNAVAILABLE","message":"broker unavailable"}`))
	}
	pause := []string{"instance", "pause", vmID}
	wait := with(pause, "--wait")
	runGolden(t, cases(
		formats("instance-pause", 0, pause, "table", "json", "name"),
		formats("instance-pause-not-uuid", exitcode.Usage, []string{"instance", "pause", "vm-1"}, "table"),
		// OFS #349: the order's outcome and the instance's state together.
		casesOf("instance-pause-wait", 0, wait, both(completed, reads(up, down)), "table", "json", "yaml"),
		casesOf("instance-pause-failed-but-paused", 0, wait, both(failed, reads(up, down)), "table", "json"),
		casesOf("instance-pause-failed", exitcode.OrderFailed, wait, both(failed, reads(up, up)), "table", "json"),
		casesOf("instance-pause-not-paused", exitcode.OrderFailed, wait, both(completed, reads(up, up)), "table", "json"),
		casesOf("instance-pause-settles", 0, wait, both(completed, reads(up, up, up, down)), "table"),
		casesOf("instance-pause-unreadable", 0, wait, both(completed, unreadable), "table", "json"),
		casesOf("instance-pause-timeout", exitcode.Timeout, with(wait, "--timeout", "40ms"), running, "table", "json"),
		casesOf("instance-pause-unknown", exitcode.Unknown, wait, unknown, "table", "json"),
		casesOf("instance-resume-wait", 0, []string{"instance", "resume", vmID, "--wait"}, both(completed, reads(down, up)), "table", "json"),
		casesOf("instance-resume-not-running", exitcode.OrderFailed, []string{"instance", "resume", vmID, "--wait"},
			both(completed, reads(down, down)), "table", "json"),
		casesOf("instance-reboot-wait", 0, []string{"instance", "reboot", vmID, "--wait"}, both(completed, reads(up, up)), "table", "json"),
		casesOf("instance-reboot-failed-but-running", exitcode.OrderFailed, []string{"instance", "reboot", vmID, "--wait"}, both(failed, reads(up, up)), "table", "json"),
	))
}

func TestGolden_InstanceDelete(t *testing.T) {
	del := []string{"instance", "delete", networkID}
	gone := on("GET", "{scope}/product-instances/"+networkID, testutil.Reply(404, "instance-gone.json"))
	failed := on("GET", "{scope}/orders/"+testutil.DeleteOrderID, testutil.Reply(200, "order-delete-failed.json"))
	tty := func(answer string) func(*harness, *testutil.Gateway) {
		return func(h *harness, _ *testutil.Gateway) { h.tty, h.stdin = true, answer }
	}
	runGolden(t, cases(
		formats("instance-delete", 0, with(del, "--yes"), "table", "json", "name"),
		formats("instance-delete-no-tty", exitcode.Usage, del, "table", "json"),
		casesOf("instance-delete-tty-yes", 0, del, tty("y\n"), "table"),
		casesOf("instance-delete-tty-no", exitcode.Usage, del, tty("n\n"), "table"),
		formats("instance-delete-wait", 0, with(del, "--yes", "--wait"), "table", "json"),
		casesOf("instance-delete-wait-failed", exitcode.OrderFailed, with(del, "--yes", "--wait"), failed, "table", "json"),
		casesOf("instance-delete-gone", exitcode.APIRefusal, with(del, "--yes"), gone, "table", "json"),
	))
}

func TestGolden_Preset(t *testing.T) {
	file := "testdata/presets/network.yaml"
	gone := on("GET", "/v2/presets/"+presetID, testutil.Reply(404, `{"code":"NOT_FOUND","message":"Preset not found"}`))
	tty := func(answer string) func(*harness, *testutil.Gateway) {
		return func(h *harness, _ *testutil.Gateway) { h.tty, h.stdin = true, answer }
	}
	runGolden(t, cases(
		formats("preset-list", 0, []string{"preset", "list", "--size", "5"}, "table", "json", "yaml", "name"),
		formats("preset-get", 0, []string{"preset", "get", presetID}, "table", "json", "yaml", "name"),
		casesOf("preset-get-gone", exitcode.APIRefusal, []string{"preset", "get", presetID}, gone, "table", "json"),
		formats("preset-create", 0, []string{"preset", "create", "-f", file}, "table", "json", "name"),
		formats("preset-create-typo", exitcode.Usage, []string{"preset", "create", "-f", "testdata/presets/typo.yaml"}, "table", "json"),
		formats("preset-create-no-file", exitcode.Usage, []string{"preset", "create", "-f", "testdata/presets/nosuch.yaml"}, "table"),
		formats("preset-delete", 0, []string{"preset", "delete", presetID, "--yes"}, "table", "json", "name"),
		formats("preset-delete-no-tty", exitcode.Usage, []string{"preset", "delete", presetID}, "table", "json"),
		casesOf("preset-delete-tty-yes", 0, []string{"preset", "delete", presetID}, tty("y\n"), "table"),
	))
}
