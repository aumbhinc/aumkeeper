package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// browser keeps cookies between requests, like one device would.
type browser struct {
	t       *testing.T
	app     http.Handler
	cookies map[string]string
}

func (b *browser) do(method, path string, form url.Values) *httptest.ResponseRecorder {
	b.t.Helper()
	req := httptest.NewRequest(method, "https://app.test"+path, strings.NewReader(form.Encode()))
	for name, value := range b.cookies {
		req.AddCookie(&http.Cookie{Name: name, Value: value})
	}
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", "https://app.test")
	}
	rec := httptest.NewRecorder()
	b.app.ServeHTTP(rec, req)
	for _, c := range rec.Result().Cookies() {
		if c.MaxAge < 0 || c.Value == "" {
			delete(b.cookies, c.Name)
		} else {
			b.cookies[c.Name] = c.Value
		}
	}
	return rec
}

// expect checks a redirect to path with the query key=value ("" skips it).
func (b *browser) expect(method, path string, form url.Values, wantPath, key, value string) {
	b.t.Helper()
	rec := b.do(method, path, form)
	u, err := url.Parse(rec.Header().Get("Location"))
	if rec.Code != http.StatusSeeOther || err != nil || u.Path != wantPath || (key != "" && u.Query().Get(key) != value) {
		b.t.Fatalf("%s %s: got %d %q, want %s?%s=%s", method, path, rec.Code, rec.Header().Get("Location"), wantPath, key, value)
	}
}

func (b *browser) page(path string) string {
	b.t.Helper()
	rec := b.do(http.MethodGet, path, nil)
	if rec.Code != http.StatusOK {
		b.t.Fatalf("GET %s: got %d %q", path, rec.Code, rec.Header().Get("Location"))
	}
	return rec.Body.String()
}

// TestStoreLogin covers the store login: owners set PINs and set up a
// device, staff sign in with their PIN and reach only their own day, and
// sessions end on Done, when idle, or when the PIN or device is removed.
func TestStoreLogin(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	t.Setenv("STORE_PIN_KEY", "test-store-pin-key-0123456789abcdef")
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_store_login")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	accounts := repository.NewAccountRepository(repos)
	owner := newAccount(t, ctx, pool, "store-owner@example.test")
	neighbor := newAccount(t, ctx, pool, "store-neighbor@example.test")
	staff := func(ws int, first string) int {
		t.Helper()
		var id int
		if err := pool.QueryRow(ctx, `INSERT INTO staff (workspace_id, first_name, last_name, job_role, email, status)
			VALUES ($1, $2, 'Lee', 'Clerk', $3, 'active') RETURNING id`, ws, first, strings.ToLower(first)+"@example.test").Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	sam, alex := staff(owner.Workspace.ID, "Sam"), staff(owner.Workspace.ID, "Alex")
	tasks := services.NewTaskService(repository.NewTaskRepository(repos))
	create := func(title string, staffID int) string {
		t.Helper()
		task, err := tasks.CreateTask(ctx, domain.Task{WorkspaceID: owner.Workspace.ID, Title: title, StaffID: staffID})
		if err != nil {
			t.Fatal(err)
		}
		return strconv.Itoa(task.ID)
	}
	samsTask, alexsTask := create("Stock the cooler", sam), create("Count the safe", alex)

	logins := 0
	login := func(u domain.User) string {
		t.Helper()
		logins++
		raw := sha256.Sum256([]byte(u.Email + "store" + strconv.Itoa(logins)))
		token := base64.RawURLEncoding.EncodeToString(raw[:])
		hash := sha256.Sum256([]byte(token))
		if err := accounts.CreateSession(ctx, u.ID, hash[:], time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return token
	}
	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	newBrowser := func(session string) *browser {
		b := &browser{t: t, app: app, cookies: map[string]string{}}
		if session != "" {
			b.cookies[handlers.SessionCookie] = session
		}
		return b
	}
	office := newBrowser(login(owner.User))
	other := newBrowser(login(neighbor.User))
	pin := func(id int) string { return "/store/pins/" + strconv.Itoa(id) }

	// Owners set PINs: 4 digits, not too easy, different for each person.
	if body := office.page("/store/setup"); !strings.Contains(body, "Sam Lee") || !strings.Contains(body, "No PIN") {
		t.Fatal("setup page should list staff without PINs")
	}
	office.expect(http.MethodPost, pin(sam), url.Values{"pin": {"1234"}}, "/store/setup", "err", "pin")
	office.expect(http.MethodPost, pin(sam), url.Values{"pin": {"12a4"}}, "/store/setup", "err", "pin")
	office.expect(http.MethodPost, pin(sam), url.Values{"pin": {"4831"}}, "/store/setup", "msg", "pin_set")
	office.expect(http.MethodPost, pin(alex), url.Values{"pin": {"4831"}}, "/store/setup", "err", "taken")
	office.expect(http.MethodPost, pin(alex), url.Values{"pin": {"5920"}}, "/store/setup", "msg", "pin_set")
	other.expect(http.MethodPost, pin(sam), url.Values{"pin": {"6071"}}, "/store/setup", "err", "missing")
	if !strings.Contains(office.page("/store/setup"), "PIN set") {
		t.Fatal("setup page should show PINs as set")
	}
	var stored []byte
	if err := pool.QueryRow(ctx, `SELECT pin_lookup FROM staff WHERE id = $1`, sam).Scan(&stored); err != nil || len(stored) != 32 || strings.Contains(string(stored), "4831") {
		t.Fatalf("PIN should be stored as a 32-byte HMAC, got %d bytes (%v)", len(stored), err)
	}

	// Setting up the store device signs the owner out on it.
	device := newBrowser(login(owner.User))
	device.expect(http.MethodPost, "/store/setup", url.Values{"name": {"Till number one"}}, "/store", "msg", "ready")
	if _, ok := device.cookies[handlers.SessionCookie]; ok {
		t.Fatal("the owner should be signed out on the store device")
	}
	if device.cookies[handlers.StoreDeviceCookie] == "" {
		t.Fatal("the store device cookie was not set")
	}
	if body := device.page("/store"); !strings.Contains(body, owner.Workspace.Name) || !strings.Contains(body, `data-k="0"`) {
		t.Fatal("the store device should show the PIN pad with the business name")
	}
	device.expect(http.MethodGet, "/", nil, "/store", "", "")
	device.expect(http.MethodGet, "/myday", nil, "/store", "", "")

	// Wrong PINs: five in a row pause PIN entry, even for the right PIN.
	for i := 0; i < services.StoreMaxFails-1; i++ {
		device.expect(http.MethodPost, "/store/signin", url.Values{"pin": {"0007"}}, "/store", "err", "wrong")
	}
	device.expect(http.MethodPost, "/store/signin", url.Values{"pin": {"0007"}}, "/store", "err", "locked")
	device.expect(http.MethodPost, "/store/signin", url.Values{"pin": {"4831"}}, "/store", "err", "locked")
	if !strings.Contains(device.page("/store"), "Too many tries") {
		t.Fatal("a paused device should say so")
	}
	if _, err := pool.Exec(ctx, `UPDATE store_devices SET locked_until = NOW() - INTERVAL '1 second'`); err != nil {
		t.Fatal(err)
	}

	// Sam signs in and sees only his own day.
	device.expect(http.MethodPost, "/store/signin", url.Values{"pin": {"4831"}}, "/myday", "msg", "store_hi")
	day := device.page("/myday")
	for _, want := range []string{"Hi, Sam", "Stock the cooler", `action="/store/signout"`, "Change PIN"} {
		if !strings.Contains(day, want) {
			t.Fatalf("My Day on the store device should contain %q", want)
		}
	}
	for _, unwanted := range []string{"Count the safe", `href="/billing"`, `href="/customers"`, "/auth/logout"} {
		if strings.Contains(day, unwanted) {
			t.Fatalf("My Day on the store device should not contain %q", unwanted)
		}
	}
	if rec := device.do(http.MethodHead, "/myday", nil); rec.Code != http.StatusOK {
		t.Fatalf("HEAD /myday keeps the session alive: got %d", rec.Code)
	}

	// Only store routes: other pages go back to My Day, other saves fail.
	for _, path := range []string{"/customers", "/dashboard", "/tasks", "/store/setup", "/staffs"} {
		device.expect(http.MethodGet, path, nil, "/myday", "", "")
	}
	if rec := device.do(http.MethodPost, "/tasks/bulk", url.Values{"action": {"cancel"}, "id": {alexsTask}}); rec.Code != http.StatusForbidden {
		t.Fatalf("bulk actions from the store login: got %d, want 403", rec.Code)
	}
	if rec := device.do(http.MethodPost, pin(sam), url.Values{"pin": {"9999"}}); rec.Code != http.StatusForbidden {
		t.Fatalf("setting PINs from the store login: got %d, want 403", rec.Code)
	}
	device.expect(http.MethodPost, "/tasks/"+alexsTask+"/action", url.Values{"action": {"start"}, "next": {"/myday"}}, "/myday", "err", "task_not_yours")
	device.expect(http.MethodPost, "/tasks/"+alexsTask+"/action", url.Values{"action": {"cancel"}, "next": {"/myday"}}, "/myday", "", "")
	if got, _ := tasks.GetTask(ctx, owner.Workspace.ID, mustAtoi(t, alexsTask)); got.Status != domain.TaskTodo {
		t.Fatal("Sam changed Alex's task from the store login")
	}
	device.expect(http.MethodPost, "/tasks/"+samsTask+"/action", url.Values{"action": {"start"}, "next": {"/myday"}}, "/myday", "msg", "task_start")
	device.expect(http.MethodPost, "/tasks/"+samsTask+"/comments", url.Values{"body": {"Out of ice"}, "next": {"/myday"}}, "/myday", "msg", "task_comment_added")
	device.expect(http.MethodPost, "/myday/clock", url.Values{"action": {"in"}}, "/myday", "msg", "in")
	var author string
	if err := pool.QueryRow(ctx, `SELECT author FROM task_comments WHERE task_id = $1`, mustAtoi(t, samsTask)).Scan(&author); err != nil || author != "Sam Lee" {
		t.Fatalf("comment author: %q %v", author, err)
	}
	var open int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM time_entries WHERE staff_id = $1 AND clock_out IS NULL`, sam).Scan(&open); err != nil || open != 1 {
		t.Fatalf("Sam should be clocked in: %d %v", open, err)
	}

	// Sam changes his PIN.
	if rec := device.do(http.MethodPost, "/store/pin", url.Values{"current": {"1111"}, "pin": {"7395"}, "again": {"7395"}}); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "current PIN didn") {
		t.Fatalf("wrong current PIN: got %d", rec.Code)
	}
	if rec := device.do(http.MethodPost, "/store/pin", url.Values{"current": {"4831"}, "pin": {"7395"}, "again": {"7396"}}); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("mismatched new PINs: got %d", rec.Code)
	}
	if rec := device.do(http.MethodPost, "/store/pin", url.Values{"current": {"4831"}, "pin": {"5920"}, "again": {"5920"}}); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("taking Alex's PIN: got %d", rec.Code)
	}
	device.expect(http.MethodPost, "/store/pin", url.Values{"current": {"4831"}, "pin": {"7395"}, "again": {"7395"}}, "/myday", "msg", "store_pin")

	// Idle: the session ends and the next tap goes back to the PIN pad.
	if _, err := pool.Exec(ctx, `UPDATE store_sessions SET expires_at = NOW() - INTERVAL '1 second'`); err != nil {
		t.Fatal(err)
	}
	device.expect(http.MethodGet, "/myday", nil, "/store", "msg", "timeout")
	if _, ok := device.cookies[handlers.StoreSessionCookie]; ok {
		t.Fatal("the ended session cookie should be cleared")
	}
	device.expect(http.MethodPost, "/store/signin", url.Values{"pin": {"4831"}}, "/store", "err", "wrong")

	// Done signs out; the next person signs in with their PIN.
	device.expect(http.MethodPost, "/store/signin", url.Values{"pin": {"7395"}}, "/myday", "msg", "store_hi")
	device.expect(http.MethodPost, "/store/signout", nil, "/store", "msg", "bye")
	device.expect(http.MethodGet, "/myday", nil, "/store", "", "")
	device.expect(http.MethodPost, "/store/signin", url.Values{"pin": {"5920"}}, "/myday", "msg", "store_hi")
	if body := device.page("/myday"); !strings.Contains(body, "Hi, Alex") || !strings.Contains(body, "Count the safe") || strings.Contains(body, "Stock the cooler") {
		t.Fatal("Alex should see his own day")
	}

	// Removing a PIN signs that person out; another business's device
	// can't use these PINs.
	office.expect(http.MethodPost, pin(alex), url.Values{"clear": {"1"}}, "/store/setup", "msg", "pin_off")
	device.expect(http.MethodGet, "/myday", nil, "/store", "msg", "timeout")
	neighborDevice := newBrowser(login(neighbor.User))
	neighborDevice.expect(http.MethodPost, "/store/setup", url.Values{"name": {"Their iPad"}}, "/store", "msg", "ready")
	neighborDevice.expect(http.MethodPost, "/store/signin", url.Values{"pin": {"7395"}}, "/store", "err", "wrong")
	if strings.Contains(other.page("/store/setup"), "Till number one") {
		t.Fatal("another business saw this store device")
	}

	// Removing the device: it shows the setup message and can't sign in.
	var deviceID int
	if err := pool.QueryRow(ctx, `SELECT id FROM store_devices WHERE workspace_id = $1`, owner.Workspace.ID).Scan(&deviceID); err != nil {
		t.Fatal(err)
	}
	other.expect(http.MethodPost, "/store/devices/"+strconv.Itoa(deviceID)+"/remove", nil, "/store/setup", "err", "missing")
	office.expect(http.MethodPost, "/store/devices/"+strconv.Itoa(deviceID)+"/remove", nil, "/store/setup", "msg", "removed")
	if !strings.Contains(device.page("/store"), "Set up this device") {
		t.Fatal("a removed device should ask to be set up again")
	}
	device.expect(http.MethodPost, "/store/signin", url.Values{"pin": {"7395"}}, "/store", "err", "nodevice")

	// Members can't set up store login.
	member, err := accounts.UpsertUser(ctx, "member@example.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`, owner.Workspace.ID, member.ID); err != nil {
		t.Fatal(err)
	}
	newBrowser(login(member)).expect(http.MethodPost, pin(sam), url.Values{"pin": {"6071"}}, "/dashboard", "err", "forbidden")
}

func mustAtoi(t *testing.T, s string) int {
	t.Helper()
	n, err := strconv.Atoi(s)
	if err != nil {
		t.Fatal(err)
	}
	return n
}
