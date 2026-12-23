package db

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestRestoreDrillWorkflowStaysSafe guards the manual restore drill (#46):
// the workflow handles a token that reaches the production database and
// creates a copy holding real customer data, so its safety rules must not
// drift in a later edit.
func TestRestoreDrillWorkflowStaysSafe(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", ".github", "workflows", "restore-drill.yml"))
	if err != nil {
		t.Fatal(err)
	}
	wf := string(raw)

	// Manual only.
	on := wf[strings.Index(wf, "\non:"):strings.Index(wf, "\npermissions:")]
	for _, trigger := range []string{"push:", "pull_request", "schedule:", "workflow_call", "workflow_run"} {
		if strings.Contains(on, trigger) {
			t.Errorf("restore drill must be manual only, found trigger %q", trigger)
		}
	}
	if !strings.Contains(on, "workflow_dispatch:") {
		t.Error("restore drill must be started by workflow_dispatch")
	}

	// Never touches the web app or its database connection.
	for _, banned := range []string{"attach", "DATABASE_URL", "aumkeeper-icy-smoke", "secrets set", "secrets unset", " deploy ", "scale count", "pg_dump", "--force"} {
		if strings.Contains(wf, banned) {
			t.Errorf("restore drill must not contain %q", banned)
		}
	}

	// Every destroy names the drill app literally, and nothing else.
	destroy := regexp.MustCompile(`apps destroy\s+([A-Za-z0-9$_{}.-]+)`)
	matches := destroy.FindAllStringSubmatch(wf, -1)
	if len(matches) == 0 {
		t.Fatal("restore drill must destroy its copy")
	}
	for _, m := range matches {
		if m[1] != "aumkeeper-db-drill" {
			t.Errorf("apps destroy may only name aumkeeper-db-drill, got %q", m[1])
		}
	}
	for _, line := range strings.Split(wf, "\n") {
		if strings.Contains(line, "destroy") && strings.Contains(line, "aumkeeper-db ") {
			t.Errorf("a destroy line names the production database: %q", line)
		}
	}

	// The destroy step always runs once preflight proved the copy is ours,
	// and fails loudly if the copy is still listed.
	step7 := wf[strings.Index(wf, `name: "Step 7`):]
	if !strings.Contains(step7, "if: always() && inputs.mode == 'full' && steps.preflight.outputs.clear == 'true'") {
		t.Error("destroy step must run always() after a successful preflight")
	}
	if !strings.Contains(step7, "exit 1") || !strings.Contains(step7, "STILL EXISTS") {
		t.Error("destroy step must fail loudly when the drill app is still listed")
	}

	// A hang in the restore or the totals fails that step early, so the
	// destroy step still has time to run inside the job's own limit.
	step3 := wf[strings.Index(wf, `name: "Step 3`):strings.Index(wf, `name: "Step 4`)]
	step4 := wf[strings.Index(wf, `name: "Step 4`):strings.Index(wf, "name: Production totals")]
	if !strings.Contains(step3, "timeout-minutes: 20") || !strings.Contains(step4, "timeout-minutes: 10") {
		t.Error("restore and drill totals steps need their own timeouts so cleanup is not starved")
	}

	// Refuses to start when a drill app already exists.
	pre := wf[strings.Index(wf, "name: Preflight"):strings.Index(wf, "name: Write the totals helper")]
	if !strings.Contains(pre, `grep -qx "$DRILL_APP"`) || !strings.Contains(pre, "already exists. Refusing") {
		t.Error("preflight must refuse to start when aumkeeper-db-drill exists")
	}
	if strings.Index(pre, "already exists. Refusing") > strings.Index(pre, "clear=true") {
		t.Error("preflight must mark the run clear only after the existence check")
	}

	// The repository is public, so no total may reach the log or summary.
	for _, line := range strings.Split(wf, "\n") {
		if strings.Contains(line, "echo") && regexp.MustCompile(`\$\{?[pd]\[|prod\.txt|drill\.txt|\$raw`).MatchString(line) && !strings.Contains(line, "case ") {
			t.Errorf("a total could be printed: %q", strings.TrimSpace(line))
		}
	}

	// The integrity checks are read-only and say pass or FAIL, never a figure.
	cs, ce := strings.Index(wf, "<<'CHECKS'"), strings.Index(wf, "\n          CHECKS\n")
	if cs < 0 || ce < cs {
		t.Fatal("integrity checks not found")
	}
	if m := regexp.MustCompile(`(?i)\b(insert|update|delete|drop|alter|truncate|copy|create)\b`).FindString(wf[cs:ce]); m != "" {
		t.Errorf("integrity checks must be read-only, found %s", m)
	}
	if !strings.Contains(wf, `grep -Eq '^([0-9a-f]{32}\|){4}[0-9]+(\|[0-9]+){4}$'`) {
		t.Error("integrity output must be validated as fingerprints and counts")
	}
	for _, line := range strings.Split(wf, "\n") {
		if strings.Contains(line, "echo") && regexp.MustCompile(`\$\{?[ab]\[`).MatchString(line) && !strings.Contains(line, "if [") {
			t.Errorf("an integrity figure could be printed: %q", strings.TrimSpace(line))
		}
	}

	// The totals query returns counts and sums only, read-only.
	sqlStart := strings.Index(wf, "<<'SQL'")
	sqlEnd := strings.Index(wf[sqlStart:], "\n          SQL\n")
	if sqlStart < 0 || sqlEnd < 0 {
		t.Fatal("totals query not found")
	}
	query := wf[sqlStart : sqlStart+sqlEnd]
	sub := regexp.MustCompile(`\(SELECT (\w+)\(`)
	if got := len(sub.FindAllString(query, -1)); got != 11 {
		t.Errorf("totals query should have 11 aggregate columns, found %d", got)
	}
	for _, m := range sub.FindAllStringSubmatch(query, -1) {
		switch m[1] {
		case "count", "sum", "max":
		default:
			t.Errorf("totals query may only aggregate with count, sum or max, found %s", m[1])
		}
	}
	if strings.Contains(query, "*)") && strings.Count(query, "count(*)") != strings.Count(query, "*)") {
		t.Error("totals query selects rows")
	}
	for _, banned := range []string{"INSERT", "UPDATE", "DELETE", "DROP", "ALTER", "TRUNCATE"} {
		if strings.Contains(strings.ToUpper(query), banned) {
			t.Errorf("totals query must be read-only, found %s", banned)
		}
	}
	if !strings.Contains(wf, "default_transaction_read_only=on") {
		t.Error("totals must run in a read-only transaction")
	}
	// Only a validated line of counts and sums may reach the log or summary.
	if !strings.Contains(wf, `grep -Eq '^[0-9]{6,}_[a-z0-9_]+(\|-?[0-9]*(\.[0-9]+)?){10}$'`) {
		t.Error("totals output must be validated as counts and sums before it is printed")
	}
	// The restore's output (it includes the new password) never reaches the log.
	if !strings.Contains(wf, `> "$RUNNER_TEMP/create.log" 2>&1`) {
		t.Error("postgres create output must be kept out of the log")
	}
}
