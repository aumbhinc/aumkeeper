package db

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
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
	if !strings.Contains(wf, "\n    timeout-minutes: 120") || sum > 115 || strings.Count(wf, "\n        timeout-minutes: ") != 8 {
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

	// The integrity checks are read-only too, and say pass or FAIL.
	if m := regexp.MustCompile(`(?i)\b(insert|update|delete|drop|alter|truncate|copy|create)\b`).FindString(checksSQL(t)); m != "" {
		t.Errorf("integrity checks must be read-only, found %s", m)
	}
	if !strings.Contains(wf, `grep -E '^([0-9a-f]{32}\|){4}[0-9]+(\|[0-9]+){4}$'`) {
		t.Error("integrity output must be validated as fingerprints and counts")
	}
	for _, line := range strings.Split(wf, "\n") {
		if strings.Contains(line, "echo") && regexp.MustCompile(`\$\{?[abc]\[`).MatchString(line) && !strings.Contains(line, "if [") {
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

// The first full run failed only at the restore, because Fly had closed the
// region to new databases (#46). Preflight, in check mode too, finds that out.
func TestRestoreDrillChecksTheRegion(t *testing.T) {
	const regions = `[{"name":"Ashburn, Virginia (US)","code":"iad"},{"name":"San Jose, California (US)","code":"sjc"}]`
	for name, c := range map[string]struct {
		region, regions string
		open            bool
	}{
		"open":              {"iad", regions, true},
		"closed":            {"dfw", regions, false},
		"part of a code":    {"ia", regions, false},
		"no regions listed": {"iad", `[]`, false},
	} {
		code, out, _ := runDrillStep(t, drillStep(t, "name: Preflight"), `case "$1 $2" in
	("apps list") echo '[{"Name":"aumkeeper-db"}]' ;;
	("platform regions") echo '`+c.regions+`' ;;
	("volumes list") echo '[{"id":"vol_abc123"}]' ;;
esac
`, map[string]string{}, "FLY_API_TOKEN=x", "MODE=check", "ORG=personal", "CONFIRM=", "REGION="+c.region, "GITHUB_OUTPUT="+filepath.Join(t.TempDir(), "output"))
		if open := code == 0; open != c.open || strings.Contains(out, "Choose another region") == c.open {
			t.Errorf("%s: exit %d, %s", name, code, out)
		}
	}
	raw, err := os.ReadFile(filepath.Join("..", ".github", "workflows", "restore-drill.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "\n      REGION: iad\n") {
		t.Error("the copy must go to a region that Fly keeps open")
	}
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

// checksSQL is the workflow's query for schema, integrity and isolation.
func checksSQL(t *testing.T) string {
	t.Helper()
	_, sql, ok := strings.Cut(drillStep(t, "name: Write the totals helper"), "<<'CHECKS'\n")
	sql, _, ended := strings.Cut(sql, "\nCHECKS\n")
	if !ok || !ended {
		t.Fatal("no integrity checks")
	}
	return sql
}

// The restored copy has to be production's equal, and sound.
func TestRestoreDrillChecksIntegrity(t *testing.T) {
	const h, x = "0123456789abcdef0123456789abcdef", "f123456789abcdef0123456789abcdef"
	good := strings.Repeat(h+"|", 4) + "0|0|0|161|0"
	for name, c := range map[string]struct {
		drill string
		pass  bool
	}{
		"same":                    {good, true},
		"another column":          {x + "|" + strings.Repeat(h+"|", 3) + "0|0|0|161|0", false},
		"another constraint":      {h + "|" + x + "|" + strings.Repeat(h+"|", 2) + "0|0|0|161|0", false},
		"a missing index":         {strings.Repeat(h+"|", 2) + x + "|" + h + "|0|0|0|161|0", false},
		"another migration":       {strings.Repeat(h+"|", 3) + x + "|0|0|0|161|0", false},
		"a broken index":          {strings.Repeat(h+"|", 4) + "1|0|0|161|0", false},
		"an unchecked constraint": {strings.Repeat(h+"|", 4) + "0|1|0|161|0", false},
		"an unbalanced journal":   {strings.Repeat(h+"|", 4) + "0|0|1|161|0", false},
		"no link was looked at":   {strings.Repeat(h+"|", 4) + "0|0|0|0|0", false},
		"a record of another":     {strings.Repeat(h+"|", 4) + "0|0|0|161|7", false},
	} {
		code, out, summary := runDrillStep(t, drillStep(t, `name: "Step 4b`), "exit 1\n", map[string]string{
			"prod-checks.txt": good + "\n", "checks.sh": "#!/usr/bin/env bash\nprintf '%s\\n' '" + c.drill + "' > \"$2\"\n",
		})
		if pass := code == 0; pass != c.pass || strings.Contains(summary, "| FAIL |") == c.pass {
			t.Errorf("%s: exit %d\n%s\n%s", name, code, out, summary)
		}
		if strings.Contains(out+summary, h[1:]) || strings.Contains(out+summary, "161") {
			t.Errorf("%s: a figure is printed: %s %s", name, out, summary)
		}
	}
	// Without an answer the step fails.
	if code, _, _ := runDrillStep(t, drillStep(t, `name: "Step 4b`), "exit 1\n", map[string]string{"prod-checks.txt": good + "\n", "checks.sh": "#!/usr/bin/env bash\nexit 1\n"}); code == 0 {
		t.Error("passed without having read the copy")
	}
	// The helper takes only fingerprints and counts for an answer.
	helper := drillStep(t, "name: Write the totals helper") + "\n\"$RUNNER_TEMP/checks.sh\" aumkeeper-db \"$RUNNER_TEMP/out\"\ncat \"$RUNNER_TEMP/out\"\n"
	if code, out, _ := runDrillStep(t, helper, "echo '"+good+"'\n", map[string]string{}); code != 0 || strings.TrimSpace(out) != good {
		t.Errorf("exit %d: %q", code, out)
	}
	if code, out, _ := runDrillStep(t, helper, "echo '"+good+"|Jane Doe'\n", map[string]string{}); code == 0 || strings.Contains(out, "Jane") {
		t.Errorf("exit %d: %q", code, out)
	}
}

// The isolation check on the real schema: it finds a record of one business
// that points at another's, also where the table has no workspace_id.
func TestRestoreDrillFindsCrossedRecords(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	const schema = "isolation_drill" // private: other packages share this database
	admin, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	if _, err := admin.Exec(ctx, "DROP SCHEMA IF EXISTS "+schema+" CASCADE; CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = admin.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE") })
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	query := strings.ReplaceAll(checksSQL(t), "'public'", "'"+schema+"'")
	crossed := func() (links, n int) {
		t.Helper()
		var a, b, c, d string
		var bad, unchecked, unbalanced int
		if err := pool.QueryRow(ctx, query).Scan(&a, &b, &c, &d, &bad, &unchecked, &unbalanced, &links, &n); err != nil {
			t.Fatal(err)
		}
		if bad+unchecked+unbalanced != 0 {
			t.Fatalf("a fresh database has %d bad indexes, %d unchecked constraints and %d unbalanced journals", bad, unchecked, unbalanced)
		}
		return links, n
	}
	links, n := crossed()
	if links < 50 || n != 0 {
		t.Fatalf("%d links checked, %d crossed", links, n)
	}

	// Every table without workspace_id that hangs on a business is known.
	owned, _, _ := strings.Cut(query, ", found AS (")
	var forgotten []string
	if err := pool.QueryRow(ctx, owned+`
		SELECT coalesce(array_agg(DISTINCT fk.child::regclass::text), '{}') FROM fk
		WHERE fk.parent IN (SELECT rel FROM owned) AND fk.child NOT IN (SELECT rel FROM owned)`).Scan(&forgotten); err != nil || len(forgotten) > 0 {
		t.Fatalf("tables whose business is not found: %v %v", forgotten, err)
	}

	// Rows with only what is under test: no triggers, foreign keys or checks.
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	exec := func(sql string) {
		t.Helper()
		if _, err := conn.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec(`DO $$ DECLARE r record; BEGIN
		FOR r IN SELECT conrelid::regclass AS rel, conname FROM pg_constraint WHERE contype = 'c' AND connamespace = '` + schema + `'::regnamespace
		LOOP EXECUTE format('ALTER TABLE %s DROP CONSTRAINT %I', r.rel, r.conname); END LOOP; END $$`)
	exec(`SET session_replication_role = replica`)
	defer func() { _, _ = conn.Exec(context.Background(), `RESET session_replication_role`) }()
	insert := func(table string, set map[string]int) {
		t.Helper()
		rows, err := conn.Query(ctx, `SELECT column_name, data_type FROM information_schema.columns
			WHERE table_schema = $1 AND table_name = $2 AND is_nullable = 'NO' AND column_default IS NULL AND is_identity = 'NO'`, schema, table)
		if err != nil {
			t.Fatal(err)
		}
		values := map[string]string{}
		for rows.Next() {
			var name, kind string
			if err := rows.Scan(&name, &kind); err != nil {
				t.Fatal(err)
			}
			values[name] = map[string]string{"text": "md5(random()::text)", "boolean": "false", "bytea": "decode(md5(random()::text), 'hex')", "date": "current_date", "timestamp with time zone": "now()"}[kind]
			if values[name] == "" {
				values[name] = "1"
			}
		}
		rows.Close()
		for name, v := range set {
			values[name] = fmt.Sprint(v)
		}
		var names, vals []string
		for name, v := range values {
			names, vals = append(names, name), append(vals, v)
		}
		exec("INSERT INTO " + table + " (" + strings.Join(names, ", ") + ") OVERRIDING SYSTEM VALUE VALUES (" + strings.Join(vals, ", ") + ")")
	}
	for _, w := range []int{1, 2} {
		for _, table := range []string{"orders", "products", "product_packs", "staff", "payroll_runs", "stock_counts", "stock_movements", "invoice_payments", "store_devices", "customers"} {
			set := map[string]int{"id": w, "workspace_id": w}
			if table == "product_packs" || table == "stock_movements" {
				set["product_id"] = w
			}
			insert(table, set)
		}
		exec(fmt.Sprintf("UPDATE orders SET customer_id = %d WHERE id = %d", w, w))
		insert("order_items", map[string]int{"id": w, "order_id": w, "product_id": w})
		insert("sale_reversals", map[string]int{"id": w, "order_id": w})
	}
	if _, n := crossed(); n != 0 {
		t.Fatalf("two sound businesses, %d crossed", n)
	}
	for _, c := range []struct{ table, own, other string }{
		{"order_items", "order_id", "product_id"},
		{"order_items", "order_id", "pack_id"},
		{"payroll_lines", "run_id", "staff_id"},
		{"stock_count_lines", "count_id", "product_id"},
		{"stock_count_lines", "count_id", "movement_id"},
		{"sale_reversal_items", "reversal_id", "item_id"},
		{"sale_reversal_tenders", "reversal_id", "payment_id"},
		{"store_sessions", "device_id", "staff_id"},
	} {
		for other, want := range map[int]int{1: 0, 2: 1} {
			set := map[string]int{c.own: 1, c.other: other}
			if _, there := set["product_id"]; !there && (c.table == "order_items" || c.table == "stock_count_lines") {
				set["product_id"] = 1
			}
			if c.table == "order_items" {
				set["id"] = 99 // 1 and 2 are taken
			}
			exec("BEGIN")
			insert(c.table, set)
			var n int
			var skip any
			if err := conn.QueryRow(ctx, query).Scan(&skip, &skip, &skip, &skip, &skip, &skip, &skip, &skip, &n); err != nil {
				t.Fatal(err)
			}
			exec("ROLLBACK")
			if n != want {
				t.Errorf("%s of business 1 with %s of business %d: %d found, want %d", c.table, c.other, other, n, want)
			}
		}
	}
}

// Check mode is red when production itself needs a look first.
func TestRestoreDrillCheckModeSaysWhatNeedsALook(t *testing.T) {
	prod := "202612230330_x|1|2|3|4|5|6|7|8|9|10|11|12|13|0"
	h := strings.Repeat("0123456789abcdef0123456789abcdef|", 4)
	for name, c := range map[string]struct {
		totals, checks string
		pass           bool
	}{
		"sound":             {prod, h + "0|0|0|61|0", true},
		"an empty ledger":   {strings.TrimSuffix(prod, "0"), h + "0|0|0|61|0", true},
		"unbalanced ledger": {strings.TrimSuffix(prod, "0") + "9", h + "0|0|0|61|0", false},
		"broken index":      {prod, h + "1|0|0|61|0", false},
		"open constraint":   {prod, h + "0|1|0|61|0", false},
		"open journal":      {prod, h + "0|0|1|61|0", false},
		"crossed record":    {prod, h + "0|0|0|61|1", false},
		"nothing looked at": {prod, h + "0|0|0|0|0", false},
	} {
		code, out, summary := runDrillStep(t, drillStep(t, "name: Production totals (check mode)"), `echo '[{"id":"vs_1","created_at":"2026-12-23T01:00:00Z","status":"created"}]'`+"\n",
			map[string]string{"prod.txt": c.totals + "\n", "prod-checks.txt": c.checks + "\n"}, "VOLUME=vol_1")
		if (code == 0) != c.pass || !strings.Contains(summary, "vs_1") || strings.Contains(out+summary, "0123456789") {
			t.Errorf("%s: exit %d\n%s\n%s", name, code, out, summary)
		}
	}
	raw, err := os.ReadFile(filepath.Join("..", ".github", "workflows", "restore-drill.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(raw), "if: always()"); n != 1 {
		t.Errorf("%d steps run after a cancel; only the one that destroys the copy may", n)
	}
}
