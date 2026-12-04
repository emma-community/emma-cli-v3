package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/emma-community/emma-cli-v3/internal/exitcode"
	"github.com/emma-community/emma-cli-v3/internal/testutil"
)

const partialHint = "some products of the order may be running and billed: do not order again; check with `emma order get "

// terminalOrder is the failed order fixture with its status replaced.
func terminalOrder(t *testing.T, status string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "testutil", "testdata", "order-status-failed.json"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Replace(string(b), `"status": "failed"`, `"status": "`+status+`"`, 1)
}

func waitTerminal(t *testing.T, status string, args ...string) result {
	t.Helper()
	h, gw := commerce(t)
	gw.On("GET", "{scope}/orders/"+orderID, testutil.Sequence(
		testutil.Reply(200, "order-status-accepted.json"), testutil.Reply(200, terminalOrder(t, status))))
	return h.run(append([]string{"order", "wait", orderID}, args...)...)
}

// TestOrderWait_PartialFailureSaysProductsMayRun (N1): a PARTIAL_FAILURE order
// exits 3 with ORDER_FAILED like a failure, and says in the message and the
// details that products may be running, so nobody orders again.
func TestOrderWait_PartialFailureSaysProductsMayRun(t *testing.T) {
	r := waitTerminal(t, "PARTIAL_FAILURE", "-o", "json")
	if r.code != exitcode.OrderFailed {
		t.Fatalf("exit %d, want 3: %s", r.code, r.err)
	}
	var rep struct {
		Error   string
		Code    string
		Details map[string]any
	}
	if err := json.Unmarshal([]byte(r.err), &rep); err != nil {
		t.Fatalf("stderr is not the error document: %v: %s", err, r.err)
	}
	if rep.Code != "ORDER_FAILED" || rep.Details["status"] != "PARTIAL_FAILURE" || rep.Details["orderId"] != orderID {
		t.Errorf("code %q, details %v", rep.Code, rep.Details)
	}
	if !strings.Contains(rep.Error, partialHint+orderID+"`") || !strings.Contains(rep.Error, "emma instance list") {
		t.Errorf("error %q lacks the partial-failure hint", rep.Error)
	}
	r = waitTerminal(t, "PARTIAL_FAILURE")
	if r.code != exitcode.OrderFailed || !strings.Contains(r.err, partialHint) {
		t.Errorf("table: exit %d, stderr %q", r.code, r.err)
	}
}

// TestOrderWait_FailedKeepsMessage (N1): a full failure reads as before, with
// the status and the order in the details.
func TestOrderWait_FailedKeepsMessage(t *testing.T) {
	r := waitTerminal(t, "failed", "-o", "json")
	if r.code != exitcode.OrderFailed {
		t.Fatalf("exit %d, want 3: %s", r.code, r.err)
	}
	if strings.Contains(r.err, "may be running") || !strings.Contains(r.err, "ended failed (provider refused the network)\"") {
		t.Errorf("failed message changed: %s", r.err)
	}
	if !strings.Contains(r.err, `"status": "failed"`) || !strings.Contains(r.err, `"orderId": "`+orderID+`"`) {
		t.Errorf("details lack status or orderId: %s", r.err)
	}
}
