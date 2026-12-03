package exitcode

import (
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

var tableRow = regexp.MustCompile(`(?m)^\s*\|\s*(\d+)\s*\|`)

func tableCodes(t *testing.T, path string) []int {
	t.Helper()
	b, err := os.ReadFile(path) //nolint:gosec // a fixed path in the repository
	if err != nil {
		t.Fatal(err)
	}
	var codes []int
	for _, m := range tableRow.FindAllStringSubmatch(string(b), -1) {
		n, _ := strconv.Atoi(m[1])
		codes = append(codes, n)
	}
	sort.Ints(codes)
	return codes
}

// TestAgentsDoc_ExitTableMatchesNames (CLI-1 AC5): the exit-code tables of
// AGENTS.md and README.md list exactly the codes the CLI can exit with.
func TestAgentsDoc_ExitTableMatchesNames(t *testing.T) {
	want := []int{OK}
	for c := range names {
		want = append(want, c)
	}
	sort.Ints(want)
	for _, doc := range []string{"../../AGENTS.md", "../../README.md"} {
		got := tableCodes(t, doc)
		if len(got) != len(want) {
			t.Errorf("%s lists exit codes %v, the CLI uses %v", doc, got, want)
			continue
		}
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("%s lists exit codes %v, the CLI uses %v", doc, got, want)
				break
			}
		}
	}
}

// TestAgentsDoc_Exit5Recipes (CLI-4 AC5): the agent guide teaches the
// recovery of an unknown outcome.
func TestAgentsDoc_Exit5Recipes(t *testing.T) {
	b, err := os.ReadFile("../../AGENTS.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(b)
	for _, want := range []string{
		"--idempotency-key", "--projection-token", "emma plan list", "emma preset list --key",
		"retryAfterSeconds", "5 s, doubling to 60 s", "ORDER_ACCEPT_STALLED", "NO_USABLE_ANSWER", "INTERRUPTED",
	} {
		if !strings.Contains(doc, want) {
			t.Errorf("AGENTS.md lacks %q", want)
		}
	}
	for _, code := range []string{CodeAcceptStalled, CodeNoUsableAnswer, names[InterruptedSIGINT]} {
		if !strings.Contains(doc, code) {
			t.Errorf("AGENTS.md lacks the code %s", code)
		}
	}
}
