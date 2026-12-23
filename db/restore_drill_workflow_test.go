package db

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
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

	// Every other step has its own limit too, and together they leave the
	// destroy step its full time.
	sum := 0
	for _, m := range regexp.MustCompile(`\n        timeout-minutes: (\d+)`).FindAllStringSubmatch(wf, -1) {
		n, _ := strconv.Atoi(m[1])
		sum += n
	}
	if !strings.Contains(wf, "\n    timeout-minutes: 120") || sum > 115 || strings.Count(wf, "\n        timeout-minutes: ") != 7 {
		t.Errorf("the steps may take %d minutes of the job's 120", sum)
	}
	if !strings.Contains(step7, "timeout -k 10 60 flyctl apps list") || !strings.Contains(step7, "timeout -k 10 150 flyctl apps destroy") {
		t.Error("a hanging call may not use up the time cleanup needs")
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
		if strings.Contains(line, "echo") && regexp.MustCompile(`\$\{?[pqd]\[|\$\{?[PQD]\b|after\.txt|prod\.txt|drill\.txt|\$raw`).MatchString(line) && !strings.Contains(line, "case ") {
			t.Errorf("a total could be printed: %q", strings.TrimSpace(line))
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
	if got := len(sub.FindAllString(query, -1)); got != 15 {
		t.Errorf("totals query should have 15 aggregate columns, found %d", got)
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
	if !strings.Contains(wf, `grep -E '^[0-9]{6,}_[a-z0-9_]+(\|-?[0-9]*(\.[0-9]+)?){14}$'`) {
		t.Error("totals output must be validated as counts and sums before it is printed")
	}
	// The restore's output (it includes the new password) never reaches the log.
	if !strings.Contains(wf, `> "$RUNNER_TEMP/create.log" 2>&1`) {
		t.Error("postgres create output must be kept out of the log")
	}
}

// drillStep returns the script of a workflow step, as GitHub hands it to
// bash.
func drillStep(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", ".github", "workflows", "restore-drill.yml"))
	if err != nil {
		t.Fatal(err)
	}
	_, step, ok := strings.Cut(string(raw), name)
	if !ok {
		t.Fatalf("no step %q", name)
	}
	_, script, _ := strings.Cut(step, "        run: |\n")
	var lines []string
	for _, l := range strings.Split(script, "\n") {
		if l != "" && !strings.HasPrefix(l, "          ") {
			break
		}
		lines = append(lines, strings.TrimPrefix(l, "          "))
	}
	return strings.Join(lines, "\n")
}

// runDrillStep runs a step with "bash -e", as GitHub does, beside a stand-in
// for flyctl, and returns its exit code, what it printed and its summary.
func runDrillStep(t *testing.T, script, flyctl string, files map[string]string, env ...string) (int, string, string) {
	t.Helper()
	for _, tool := range []string{"bash", "jq", "awk"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not installed", tool)
		}
	}
	dir := t.TempDir()
	files["bin/flyctl"] = "#!/usr/bin/env bash\n" + flyctl
	files["step.sh"] = script
	for name, body := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	summary := filepath.Join(dir, "summary")
	cmd := exec.Command("bash", "-e", filepath.Join(dir, "step.sh"))
	cmd.Env = append(os.Environ(), append([]string{
		"PATH=" + filepath.Join(dir, "bin") + ":" + os.Getenv("PATH"), "RUNNER_TEMP=" + dir, "GITHUB_STEP_SUMMARY=" + summary, "GITHUB_ENV=" + filepath.Join(dir, "env"),
		"SOURCE_APP=aumkeeper-db", "DRILL_APP=aumkeeper-db-drill", "DRILL_PAUSE=0", "DIR=" + dir,
	}, env...)...)
	out, err := cmd.CombinedOutput()
	code := 0
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	said, _ := os.ReadFile(summary)
	return code, string(out), string(said)
}

// The copy holds real customer data: the step says it is gone only when it
// is, keeps trying, and otherwise fails loudly.
func TestRestoreDrillDestroysItsCopy(t *testing.T) {
	const both, one = `[{"Name":"aumkeeper-db"},{"Name":"aumkeeper-db-drill"}]`, `[{"Name":"aumkeeper-db"}]`
	destroy := `if [ "$1 $2" = "apps destroy" ]; then echo x >> $DIR/destroyed; [ "$3" = aumkeeper-db-drill ] || touch $DIR/WRONG; `
	for name, c := range map[string]struct {
		flyctl string
		gone   bool
	}{
		"already gone":           {destroy + `exit 0; fi; echo '` + one + `'`, true},
		"destroyed at once":      {destroy + `exit 0; fi; if [ -e $DIR/destroyed ]; then echo '` + one + `'; else echo '` + both + `'; fi`, true},
		"destroy fails at first": {destroy + `exit 1; fi; if [ "$(wc -l < $DIR/destroyed 2>/dev/null || echo 0)" -ge 3 ]; then echo '` + one + `'; else echo '` + both + `'; fi`, true},
		"never destroyed":        {destroy + `exit 1; fi; echo '` + both + `'`, false},
		"the list fails":         {destroy + `exit 0; fi; echo token rejected >&2; exit 1`, false},
		"the list is empty":      {destroy + `exit 0; fi; echo '[]'`, false},
		"the list is not JSON":   {destroy + `exit 0; fi; echo oops`, false},
		"the list says nothing":  {destroy + `exit 0; fi`, false},
	} {
		t.Run(name, func(t *testing.T) {
			code, out, summary := runDrillStep(t, drillStep(t, `name: "Step 7`), c.flyctl+"\n", map[string]string{})
			if gone := code == 0; gone != c.gone || strings.Contains(summary, "destroyed and no longer listed") != c.gone || strings.Contains(summary, "Destroy it by hand now") == c.gone {
				t.Errorf("exit %d\n%s\n%s", code, out, summary)
			}
		})
	}
}

// Only a copy whose totals match passes, and no total is ever printed.
func TestRestoreDrillComparesWithoutPrinting(t *testing.T) {
	const (
		v     = "202612230330_workspace_currency|"
		big   = v + "40|61|7313|81234|917|1042|15731.50|9128.25|37|811|640|5120|2468013|0"
		later = v + "40|61|7313|81230|918|1044|15790.50|9187.25|37|813|642|5128|2473913|0"
		small = v + "6|6|12|40|4|4|1003|1000|6|4|4|16|200300|0"
		empty = v + "1|1|0||0|0|||1|0|0|0||"
	)
	for name, c := range map[string]struct {
		before, after, drill string
		pass                 bool
	}{
		"same":                         {big, big, big, true},
		"sales during the snapshot":    {big, later, v + "40|61|7313|81232|917|1043|15760.50|9157.25|37|812|641|5124|2470963|0", true},
		"as before the snapshot":       {big, later, big, true},
		"a business with nothing":      {empty, empty, empty, true},
		"the first sale ever":          {empty, v + "1|1|1|5|0|1|9|9|1|1|1|2|900|0", empty, true},
		"no products":                  {big, big, v + "40|61|0||917|1042|15731.50|9128.25|37|811|640|5120|2468013|0", false},
		"half the orders":              {big, big, v + "40|61|7313|81234|917|521|15731.50|9128.25|37|811|640|5120|2468013|0", false},
		"one customer short":           {big, big, v + "40|61|7313|81234|916|1042|15731.50|9128.25|37|811|640|5120|2468013|0", false},
		"more than production":         {big, later, v + "40|61|7313|81234|917|1045|15731.50|9128.25|37|811|640|5120|2468013|0", false},
		"older migration":              {big, big, strings.Replace(big, v, "202612222359_one_time_entry_keys|", 1), false},
		"unbalanced ledger":            {big, big, strings.TrimSuffix(big, "0") + "4417", false},
		"one of six businesses":        {small, small, v + "1|1|12|40|4|4|1003|1000|1|4|4|16|200300|0", false},
		"three small invoices lost":    {small, small, v + "6|6|12|40|4|1|1000|1000|6|1|1|4|200000|0", false},
		"zero where nothing was":       {empty, empty, v + "1|1|0|0|0|0|||1|0|0|0||", false},
		"an empty ledger":              {small, small, v + "6|6|12|40|4|4|1003|1000|6|4|4|0||", false},
		"only the ledger total blank":  {small, small, strings.TrimSuffix(small, "0"), false},
		"an invoice line's value lost": {small, small, v + "6|6|12|40|4|4|998.50|1000|6|4|4|16|200300|0", false},
	} {
		t.Run(name, func(t *testing.T) {
			code, out, summary := runDrillStep(t, drillStep(t, `name: "Step 4`), "exit 1\n", map[string]string{
				"prod.txt": c.before + "\n", "after.txt": c.after + "\n", "totals.sh": "#!/usr/bin/env bash\nprintf '%s\\n' '" + c.drill + "' > \"$2\"\n",
			}, "START=1000", "SNAP_AT=400")
			if pass := code == 0; pass != c.pass || strings.Contains(summary, "| FAIL |") == c.pass {
				t.Errorf("exit %d\n%s\n%s", code, out, summary)
			}
			for _, figure := range []string{"7313", "81234", "1042", "15731", "9128", "4417", "2468013", "200300", "521 "} {
				if strings.Contains(out+summary, figure) {
					t.Errorf("a total is printed: %s\n%s\n%s", figure, out, summary)
				}
			}
		})
	}
}

// Whatever the database machine or flyctl says, the log gets fixed words.
func TestRestoreDrillNeverPrintsWhatTheMachineSays(t *testing.T) {
	const secret = "x%zz9-hunter2"
	helper := drillStep(t, "name: Write the totals helper") + "\n\"$RUNNER_TEMP/totals.sh\" aumkeeper-db \"$RUNNER_TEMP/out\"\n"
	for name, c := range map[string]struct{ says, want string }{
		"password in an error": {"echo 'invalid percent-encoded token: " + secret + "' >&2; echo '" + secret + "'; exit 1", "ssh session could not be opened"},
		"login refused":        {"echo DRILL_NO_LOGIN; echo '" + secret + "' >&2", "refused the login"},
		"rows, not totals":     {"echo '202612230330_x|" + secret + "|2|3|4|5|6|7|8|9|10|11|12|13|0'", "could not be opened"},
	} {
		code, out, summary := runDrillStep(t, helper, c.says+"\n", map[string]string{})
		if code == 0 || strings.Contains(out+summary, secret) || !strings.Contains(out, c.want) {
			t.Errorf("%s: exit %d, %q %q", name, code, out, summary)
		}
	}
	// The real script against a stand-in for psql: the password reaches it
	// only through the environment.
	code, out, _ := runDrillStep(t, helper+"cat $RUNNER_TEMP/out $DIR/args\n",
		`last="${@: -1}"; export OPERATOR_PASSWORD='`+secret+`'; eval "$last"`+"\n",
		map[string]string{"bin/psql": "#!/usr/bin/env bash\necho \"$@\" >> $DIR/args\n[ \"$PGPASSWORD\" = '" + secret + "' ] || exit 9\ncase \"$*\" in (*pg_database*) echo app ;; (*) cat > /dev/null; echo '202612230330_x|1|2|3|4|5|6|7|8|9|10|11|12|13|0' ;; esac\n"})
	if code != 0 || !strings.Contains(out, "202612230330_x|1|2") || strings.Contains(out, secret) {
		t.Errorf("exit %d: %s", code, out)
	}
}
