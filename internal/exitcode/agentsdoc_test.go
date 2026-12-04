package exitcode

import (
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// tableRow is a row of an exit-code table: | code | NAME | meaning |.
var tableRow = regexp.MustCompile(`(?m)^\s*\|\s*(\d+)\s*\|\s*([A-Z_]+)\s*\|`)

// tableNames returns the code name of each exit code a document's table lists.
func tableNames(t *testing.T, path string) map[int][]string {
	t.Helper()
	b, err := os.ReadFile(path) //nolint:gosec // a fixed path in the repository
	if err != nil {
		t.Fatal(err)
	}
	rows := map[int][]string{}
	for _, m := range tableRow.FindAllStringSubmatch(string(b), -1) {
		n, _ := strconv.Atoi(m[1])
		rows[n] = append(rows[n], m[2])
	}
	return rows
}

// TestAgentsDoc_ExitTableMatchesNames (CLI-1 AC5): the exit-code tables of
// AGENTS.md and README.md list exactly the codes the CLI can exit with, each
// under the name its error report carries.
func TestAgentsDoc_ExitTableMatchesNames(t *testing.T) {
	for _, doc := range []string{"../../AGENTS.md", "../../README.md"} {
		got := tableNames(t, doc)
		if len(got) != len(names) {
			t.Errorf("%s lists %d exit codes %v, the CLI uses %d: %v", doc, len(got), got, len(names), names)
		}
		for code, name := range names {
			if rows := got[code]; len(rows) != 1 || rows[0] != name {
				t.Errorf("%s: exit %d is listed as %v, the CLI names it %s", doc, code, rows, name)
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
		"retryAfterSeconds", "may have been processed", "emma plan get", "emma preset get", "5 s, doubling to 60 s", "ORDER_ACCEPT_STALLED", "NO_USABLE_ANSWER", "INTERRUPTED",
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
