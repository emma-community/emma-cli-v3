package cli

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"connectrpc.com/connect"

	emma "github.com/emma-community/emma-go-sdk-v3"

	"github.com/emma-community/emma-cli-v3/internal/microvm/envd/process"
	"github.com/emma-community/emma-cli-v3/internal/microvm/envd/process/processconnect"
	"github.com/emma-community/emma-cli-v3/internal/testutil"
)

// A user with the normal emma login and no microVM setting runs a command:
// the gateway gets the admission, then the start, both with the login's token
// and no other credential.
func TestMicroVMExec_NeedsOnlyTheEmmaLogin(t *testing.T) {
	gw := testutil.NewGateway(t)
	gw.On("GET", "{scope}/product-instances/"+microVMInstance, testutil.Reply(http.StatusOK, "instance-microvm.json"))
	var calls []string
	seen := func(r *http.Request) {
		calls = append(calls, r.Method+" "+strings.TrimPrefix(r.URL.Path, gw.Scope()))
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") || r.Header.Get("X-API-Key") != "" || r.Header.Get("X-Access-Token") != "" {
			t.Errorf("%s: want the login's bearer token and no other credential", r.URL.Path)
		}
	}
	mv := "{scope}/product-instances/" + microVMInstance + "/microvm"
	gw.On("POST", mv+"/refreshes", func(w http.ResponseWriter, r *http.Request) {
		seen(r)
		w.WriteHeader(http.StatusNoContent)
	})
	start := connect.NewServerStreamHandler(processconnect.ProcessStartProcedure,
		func(_ context.Context, _ *connect.Request[process.StartRequest], s *connect.ServerStream[process.StartResponse]) error {
			for _, ev := range testutil.Run([]byte("hello\n"), []byte("warn\n"), 0) {
				if err := s.Send(&process.StartResponse{Event: ev}); err != nil {
					return err
				}
			}
			return nil
		})
	gw.On("POST", mv+"/process.Process/Start", func(w http.ResponseWriter, r *http.Request) {
		seen(r)
		start.ServeHTTP(w, r)
	})

	h := newHarness(t)
	h.http = gw.Client()
	h.env[emma.EnvAPIURL] = gw.URL()
	h.env[emma.EnvClientID] = testutil.ClientID
	h.env[emma.EnvClientSecret] = testutil.ClientSecret
	r := h.run("microvm", "exec", microVMInstance, "--", "echo", "hello")
	if r.code != 0 || r.out != "hello\n" || r.err != "warn\n" {
		t.Fatalf("exit %d, stdout %q, stderr %q", r.code, r.out, r.err)
	}
	base := "POST /product-instances/" + microVMInstance + "/microvm/"
	if want := []string{base + "refreshes", base + "process.Process/Start"}; !slices.Equal(calls, want) {
		t.Errorf("calls %q, want %q", calls, want)
	}
}
