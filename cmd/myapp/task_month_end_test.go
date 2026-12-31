package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/csv"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// A task due on the 31st of every month comes back on the last day of a short
// month and then on the 31st again (#1691). Changing its title keeps the 31st;
// changing its date or how often it repeats starts from the new date.
func TestMonthEndTaskComesBackOnItsDay(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_task_month_end")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	accounts := repository.NewAccountRepository(repository.New(pool))
	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	signIn := func(email, letter string) (*browser, int) {
		t.Helper()
		acct := newAccount(t, ctx, pool, email)
		token := strings.Repeat(letter, 43)
		if err := accounts.CreateSession(ctx, acct.User.ID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return &browser{t: t, app: app, cookies: map[string]string{"aumkeeper_session": token}}, acct.Workspace.ID
	}
	owner, ws := signIn("month-end@example.test", "m")
	neighbor, _ := signIn("month-end-neighbor@example.test", "n")

	form := func(title, due, repeat string) url.Values {
		return url.Values{"title": {title}, "priority": {"medium"}, "dueDate": {due}, "repeat": {repeat}}
	}
	// open is the one task with this title still to do.
	open := func(title string) (path, due string) {
		t.Helper()
		var id int
		if err := pool.QueryRow(ctx, `SELECT id, due_date::text FROM tasks WHERE workspace_id = $1 AND title = $2 AND status = 'todo'`,
			ws, title).Scan(&id, &due); err != nil {
			t.Fatalf("open %q: %v", title, err)
		}
		return "/tasks/" + strconv.Itoa(id), due
	}
	finish := func(title, want string) {
		t.Helper()
		path, _ := open(title)
		owner.expect(http.MethodPost, path+"/action", url.Values{"action": {"done"}}, "/tasks", "msg", "task_done")
		if _, due := open(title); due != want {
			t.Fatalf("%s: next due %s, want %s", title, due, want)
		}
	}
	add := func(title, due string) {
		t.Helper()
		owner.expect(http.MethodPost, "/addtask", form(title, due, "monthly"), "/tasks", "msg", "task_added")
	}
	edit := func(from, title, due, repeat string) {
		t.Helper()
		path, _ := open(from)
		owner.expect(http.MethodPost, path+"/edit", form(title, due, repeat), "/tasks", "msg", "task_updated")
	}

	// Dates far ahead, so today's date doesn't decide them. 2052 is a leap year.
	add("Pay the rent", "2051-01-31")
	for _, want := range []string{"2051-02-28", "2051-03-31", "2051-04-30", "2051-05-31"} {
		finish("Pay the rent", want)
	}
	add("Read the meter", "2052-01-31")
	finish("Read the meter", "2052-02-29")
	edit("Read the meter", "Read both meters", "2052-02-29", "monthly") // the title alone
	path, _ := open("Read both meters")
	neighbor.expect(http.MethodPost, path+"/edit", form("Read both meters", "2052-02-10", "monthly"), "/tasks", "err", "task_missing")
	finish("Read both meters", "2052-03-31")
	finish("Read both meters", "2052-04-30")

	add("Count the safe", "2051-01-31")
	finish("Count the safe", "2051-02-28")
	edit("Count the safe", "Count the safe", "2051-04-30", "monthly") // a new date, itself a month end
	finish("Count the safe", "2051-05-30")

	add("Clean the vents", "2051-01-31")
	finish("Clean the vents", "2051-02-28")
	edit("Clean the vents", "Clean the vents", "2051-02-28", "weekly")
	edit("Clean the vents", "Clean the vents", "2051-02-28", "monthly")
	finish("Clean the vents", "2051-03-28")

	// Older code, still running while this deploys, moves dates without
	// knowing about the kept day. The new date wins.
	add("Test the alarm", "2051-01-31")
	finish("Test the alarm", "2051-02-28")
	if _, err := pool.Exec(ctx, `UPDATE tasks SET due_date = '2051-03-15' WHERE workspace_id = $1 AND title = 'Test the alarm' AND status = 'todo'`, ws); err != nil {
		t.Fatal(err)
	}
	finish("Test the alarm", "2051-04-15")

	// A task from before has no kept day and goes by its own date.
	if _, err := pool.Exec(ctx, `INSERT INTO tasks (workspace_id, title, due_date, repeat) VALUES ($1, 'Older task', '2051-02-28', 'monthly')`, ws); err != nil {
		t.Fatal(err)
	}
	finish("Older task", "2051-03-28")

	// The database refuses a day no month has, and the owner's export has it.
	for _, day := range []int{0, 32} {
		if _, err := pool.Exec(ctx, `UPDATE tasks SET repeat_day = $2 WHERE workspace_id = $1`, ws, day); err == nil {
			t.Errorf("repeat day %d was saved", day)
		}
	}
	body := owner.do(http.MethodGet, "/data/export.zip", nil).Body.Bytes()
	zr, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	f, err := zr.Open("tasks.csv")
	if err != nil {
		t.Fatal(err)
	}
	rows, err := csv.NewReader(f).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	col := map[string]int{}
	for i, name := range rows[0] {
		col[name] = i
	}
	found := false
	for _, row := range rows[1:] {
		if row[col["title"]] == "Pay the rent" && row[col["status"]] == "todo" {
			found = true
			if i, ok := col["repeat_day"]; !ok || row[i] != "31" {
				t.Errorf("the export should say the task repeats on the 31st: %v", row)
			}
		}
	}
	if !found {
		t.Error("the open task is missing from the export")
	}
}
