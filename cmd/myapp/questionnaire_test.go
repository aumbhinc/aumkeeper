package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"html"
	"image"
	"image/jpeg"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/mail"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// lockedMail keeps emails sent from the background.
type lockedMail struct {
	mu  sync.Mutex
	out []mail.Message
}

func (n *lockedMail) Send(_ context.Context, m mail.Message) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.out = append(n.out, m)
	return nil
}

func (n *lockedMail) messages() []mail.Message {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]mail.Message(nil), n.out...)
}

// An owner answers the setup questions from a private link, without signing
// in, and later applies them signed in (#1569): through the real pages.
func TestOwnerQuestionnaire(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("set TEST_DATABASE_URL to run")
	}
	t.Setenv("BASE_URL", "https://app.test")
	t.Setenv("ADMIN_EMAILS", "founder@example.test")
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_questionnaire")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	mails := &lockedMail{}
	app := secureHandler(buildRoutesWithMailer(render.NewRenderer(loadTemplates(t), false), pool, mails), true)
	accounts := repository.NewAccountRepository(repository.New(pool))
	signIn := func(email, letter string) (*browser, int) {
		t.Helper()
		acct := newAccount(t, ctx, pool, email)
		token := strings.Repeat(letter, 43)
		if err := accounts.CreateSession(ctx, acct.User.ID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return &browser{t: t, app: app, cookies: map[string]string{handlers.SessionCookie: token}}, acct.Workspace.ID
	}
	founder, _ := signIn("founder@example.test", "f")
	owner, ws := signIn("owner@example.test", "o")
	neighbor, other := signIn("neighbor@example.test", "n")
	for id, slug := range map[int]string{ws: "corner-kitchen", other: "neighbor-shop"} {
		if err := repository.SaveStorefront(ctx, pool, id, repository.Storefront{WorkspaceID: id, Slug: slug, DisplayName: "Store " + slug, PickupAddress: "1 Old Rd", PublicPhone: "555-010-0100", Enabled: true}); err != nil {
			t.Fatal(err)
		}
	}
	nobody := &browser{t: t, app: app, cookies: map[string]string{}}
	text := func(q string, args ...any) (s string) {
		t.Helper()
		if err := pool.QueryRow(ctx, q, args...).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	status := func(what string, rec *httptest.ResponseRecorder, want int) *httptest.ResponseRecorder {
		t.Helper()
		if rec.Code != want {
			t.Errorf("%s: %d, want %d\n%.300s", what, rec.Code, want, rec.Body.String())
		}
		return rec
	}
	says := func(what, page string, wants ...string) {
		t.Helper()
		for _, want := range wants {
			if !strings.Contains(html.UnescapeString(page), want) {
				t.Errorf("%s: doesn't say %q", what, want)
			}
		}
	}

	// Staff make the link. Nobody else can, and nothing is sent.
	const admin = handlers.AdminQuestionnairesPath
	status("the owner opens the staff page", owner.do(http.MethodGet, admin, nil), http.StatusNotFound)
	status("the owner makes a link", owner.do(http.MethodPost, admin, url.Values{"business": {strconv.Itoa(other)}}), http.StatusNotFound)
	link := func() string {
		t.Helper()
		page := status("make a link", founder.do(http.MethodPost, admin, url.Values{"business": {strconv.Itoa(ws)}}), http.StatusOK).Body.String()
		m := regexp.MustCompile(`https://app\.test(/questions\?t=[A-Za-z0-9_-]{43})<`).FindStringSubmatch(page)
		if m == nil {
			t.Fatalf("no link on the page: %.500s", page)
		}
		return m[1]
	}
	old := link()
	at := link() // a new link replaces the lost one
	status("a replaced link", nobody.do(http.MethodGet, old, nil), http.StatusNotFound)
	if strings.Contains(founder.page(admin), at) || len(mails.messages()) != 0 {
		t.Error("the link is shown again, or something was sent")
	}
	if n := text(`SELECT count(*)::text FROM owner_questionnaires WHERE encode(token_hash, 'escape') LIKE '%' || $1 || '%'`, strings.TrimPrefix(at, "/questions?t=")); n != "0" {
		t.Error("the link itself is stored")
	}
	token := strings.TrimPrefix(at, "/questions")

	// The owner opens it without an account and finds what is known.
	page := nobody.page(at)
	says("the questions", page, "Store corner-kitchen", "1 Old Rd", "555-010-0100", "This is what your store shows now", "No sign-up needed", "12 of 12")
	for _, bad := range []string{"/questions", "/questions?t=", "/questions?t=" + strings.Repeat("A", 43), at + "x"} {
		status("a guessed link", nobody.do(http.MethodGet, bad, nil), http.StatusNotFound)
	}
	for name, want := range map[string]string{"Cache-Control": "no-store", "Referrer-Policy": "same-origin", "X-Robots-Tag": "noindex, nofollow"} {
		if got := nobody.do(http.MethodGet, at, nil).Header().Get(name); got != want {
			t.Errorf("%s: %q", name, got)
		}
	}

	// Answers save one by one, and only known ones.
	save := func(form url.Values) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "https://app.test/questions/save"+token, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", "https://app.test")
		req.Header.Set("X-Requested-With", "fetch")
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		return rec
	}
	const hostile = `<script>alert(1)</script>"'`
	status("save", save(url.Values{"address": {"22 New Ave\r\nSuite 3"}, "enabled": {"false"}, "slug": {"stolen"}}), http.StatusNoContent)
	status("save", save(url.Values{"anything": {hostile}}), http.StatusNoContent)
	status("too long", save(url.Values{"name": {strings.Repeat("x", 121)}}), http.StatusUnprocessableEntity)
	status("not text", save(url.Values{"name": {"a\x00b"}}), http.StatusUnprocessableEntity)
	if got := text(`SELECT string_agg(k, ',' ORDER BY k) FROM owner_questionnaires, jsonb_object_keys(answers) k WHERE workspace_id = $1`, ws); got != "address,anything" {
		t.Errorf("saved %s", got)
	}
	page = nobody.page(at) // later, on another phone
	says("coming back", page, "22 New Ave\nSuite 3")
	if strings.Contains(page, "<script>alert") {
		t.Error("an answer runs as code")
	}
	foreign := httptest.NewRequest(http.MethodPost, "https://app.test/questions/save"+token, strings.NewReader("name=Hijack"))
	foreign.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	foreign.Header.Set("Origin", "https://evil.test")
	blocked := httptest.NewRecorder()
	app.ServeHTTP(blocked, foreign)
	status("another site", blocked, http.StatusForbidden)

	// Photos: a real one is kept without where it was taken; others are refused.
	var jpg bytes.Buffer
	if err := jpeg.Encode(&jpg, image.NewGray(image.Rect(0, 0, 30, 20)), nil); err != nil {
		t.Fatal(err)
	}
	exif := append([]byte{0xFF, 0xE1}, binary.BigEndian.AppendUint16(nil, 2+15)...)
	located := append(append(append([]byte{}, jpg.Bytes()[:2]...), append(exif, "Exif\x00\x00GPS 27.7N"[:]...)...), jpg.Bytes()[2:]...)
	upload := func(question string, data []byte) *httptest.ResponseRecorder {
		t.Helper()
		var body bytes.Buffer
		m := multipart.NewWriter(&body)
		m.WriteField("question", question)
		f, _ := m.CreateFormFile("file", "menu.jpg")
		f.Write(data)
		m.Close()
		req := httptest.NewRequest(http.MethodPost, "https://app.test/questions/files"+token, &body)
		req.Header.Set("Content-Type", m.FormDataContentType())
		req.Header.Set("Origin", "https://app.test")
		req.Header.Set("X-Requested-With", "fetch")
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		return rec
	}
	for range 2 { // sent again after a lost connection
		status("a photo", upload("menu", located), http.StatusNoContent)
	}
	status("a PDF", upload("menu", []byte("%PDF-1.4 menu")), http.StatusNoContent)
	status("a page posing as a photo", upload("menu", []byte("<html><script>alert(1)</script>")), http.StatusUnprocessableEntity)
	status("a photo for a text question", upload("name", jpg.Bytes()), http.StatusBadRequest)
	if got := text(`SELECT string_agg(content_type, ',' ORDER BY id) FROM owner_questionnaire_files WHERE workspace_id = $1`, ws); got != "image/jpeg,application/pdf" {
		t.Errorf("files: %s", got)
	}
	if n := text(`SELECT count(*)::text FROM owner_questionnaire_files WHERE position('GPS'::bytea IN data) > 0`); n != "0" {
		t.Error("a photo still says where it was taken")
	}
	file := text(`SELECT min(id)::text FROM owner_questionnaire_files`)
	if rec := status("the owner's own photo", nobody.do(http.MethodGet, "/questions/files/"+file+token, nil), http.StatusOK); rec.Header().Get("Content-Type") != "image/jpeg" {
		t.Errorf("served as %s", rec.Header().Get("Content-Type"))
	}
	status("a photo without the link", nobody.do(http.MethodGet, "/questions/files/"+file, nil), http.StatusNotFound)

	// Sending with a mistake keeps the answers and says what to fix.
	answers := url.Values{"name": {"Corner Kitchen"}, "address": {"22 New Ave"}, "phone": {"call me"}, "prep": {"15"}, "arrival": {"Come to the food counter."}, "payment": {"Cash and cards"}, "choices": {""}}
	for d := range 7 {
		answers.Set("opens-"+strconv.Itoa(d), "06:00")
		answers.Set("closes-"+strconv.Itoa(d), "22:00")
	}
	says("a mistake", status("a wrong phone", nobody.do(http.MethodPost, at, answers), http.StatusUnprocessableEntity).Body.String(), "Enter a phone number with its area code", "Corner Kitchen", "Your answers are saved")
	if len(mails.messages()) != 0 {
		t.Error("the founder was told before the answers were sent")
	}
	answers.Set("phone", "555-010-0199")
	for range 2 { // a double tap
		status("send", nobody.do(http.MethodPost, at, answers), http.StatusSeeOther)
	}
	says("sent", nobody.page(at+"&sent=1"), "Thank you, we have your answers", "Your live store hasn't changed yet")

	// The founder is told once, without the answers.
	for n := 0; n < 100 && len(mails.messages()) == 0; n++ {
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	sent := mails.messages()
	if len(sent) != 1 || sent[0].To != "founder@example.test" || !strings.Contains(sent[0].Body, "https://app.test/admin/questionnaires/") || strings.Contains(sent[0].Body, "22 New Ave") || strings.Contains(sent[0].Body, "questions?t=") {
		t.Fatalf("notices: %+v", sent)
	}
	q := text(`SELECT id::text FROM owner_questionnaires WHERE workspace_id = $1`, ws)
	says("staff read them", founder.page(admin+"/"+q), "Cash and cards", "Come to the food counter", "Sent by the owner")
	status("staff open a photo", founder.do(http.MethodGet, admin+"/"+q+"/files/"+file, nil), http.StatusOK)
	status("a neighbor reads them", neighbor.do(http.MethodGet, admin+"/"+q, nil), http.StatusNotFound)

	// Nothing is live until the signed-in owner says so.
	const live = `SELECT display_name || '|' || pickup_address || '|' || public_phone || '|' || arrival_instructions || '|' || pickup_prep_minutes || '|' || slug || '|' || enabled || '|' ||
		(SELECT count(*) FROM storefront_pickup_hours h WHERE h.workspace_id = s.workspace_id) FROM storefronts s WHERE workspace_id = $1`
	if got := text(live, ws); got != "Store corner-kitchen|1 Old Rd|555-010-0100||0|corner-kitchen|true|0" {
		t.Errorf("the link changed the live store: %s", got)
	}
	const setup = handlers.SetupAnswersPath
	if rec := nobody.do(http.MethodGet, setup, nil); rec.Code == http.StatusOK {
		t.Error("the answers show without signing in")
	}
	says("a neighbor", neighbor.page(setup), "There are no setup answers")
	status("a neighbor opens a photo", neighbor.do(http.MethodGet, setup+"/files/"+file, nil), http.StatusOK) // the page says there are none
	if strings.Contains(neighbor.do(http.MethodGet, setup+"/files/"+file, nil).Header().Get("Content-Type"), "image") {
		t.Error("a neighbor got the photo")
	}
	says("the dashboard", owner.page("/dashboard"), "Your setup answers are ready")
	page = owner.page(setup)
	says("compare", page, "1 Old Rd", "22 New Ave", "Corner Kitchen", "Use these answers", "Nothing yet")
	apply := func(page string) url.Values {
		t.Helper()
		out := url.Values{}
		for _, k := range []string{"revision", "shown"} {
			m := regexp.MustCompile(`name="` + k + `" value="([^"]+)"`).FindStringSubmatch(page)
			if m == nil {
				t.Fatalf("no %s on the page", k)
			}
			out.Set(k, m[1])
		}
		return out
	}

	// Someone with the link changes an answer after the owner looked: refused.
	status("a late change", save(url.Values{"phone": {"555-666-6666"}}), http.StatusNoContent)
	says("a late change", status("apply an unseen answer", owner.do(http.MethodPost, setup, apply(page)), http.StatusConflict).Body.String(), "nothing was applied", "555-666-6666")
	status("put it back", save(url.Values{"phone": {"555-010-0199"}}), http.StatusNoContent)
	// So is one after the store itself changed.
	page = owner.page(setup)
	if _, err := pool.Exec(ctx, `UPDATE storefronts SET pickup_address = '5 Moved St' WHERE workspace_id = $1`, ws); err != nil {
		t.Fatal(err)
	}
	says("the store changed", status("apply over a change", owner.do(http.MethodPost, setup, apply(page)), http.StatusConflict).Body.String(), "5 Moved St")
	if _, err := pool.Exec(ctx, `UPDATE workspace_members SET role = 'admin' WHERE workspace_id = $1`, ws); err != nil {
		t.Fatal(err)
	}
	status("an administrator applies", owner.do(http.MethodPost, setup, apply(owner.do(http.MethodGet, "/", nil).Body.String()+page)), http.StatusForbidden)
	if _, err := pool.Exec(ctx, `UPDATE workspace_members SET role = 'owner' WHERE workspace_id = $1`, ws); err != nil {
		t.Fatal(err)
	}
	form := apply(owner.page(setup))
	for range 2 {
		status("apply", owner.do(http.MethodPost, setup, form), http.StatusSeeOther)
	}
	if got := text(live, ws); got != "Corner Kitchen|22 New Ave|555-010-0199|Come to the food counter.|15|corner-kitchen|true|7" {
		t.Errorf("applied: %s", got)
	}
	if got := text(live, other); got != "Store neighbor-shop|1 Old Rd|555-010-0100||0|neighbor-shop|true|0" {
		t.Errorf("another business changed: %s", got)
	}
	if n := text(`SELECT count(*)::text FROM prospect_audit WHERE workspace_id = $1 AND action = 'questionnaire_applied'`, ws); n != "1" {
		t.Errorf("applied %s times", n)
	}
	says("done", owner.page(setup+"?done=1"), "Your store is up to date", "Add your menu")
	if strings.Contains(owner.page("/dashboard"), "Your setup answers are ready") {
		t.Error("the dashboard still asks")
	}
	status("the link after that", nobody.do(http.MethodGet, at, nil), http.StatusNotFound)
	status("a save after that", save(url.Values{"name": {"Late"}}), http.StatusNotFound)

	// Stopped and expired links are as dead as guessed ones.
	stopped := link()
	id := text(`SELECT max(id)::text FROM owner_questionnaires WHERE workspace_id = $1`, ws)
	status("stop", founder.do(http.MethodPost, admin+"/"+id+"/revoke", url.Values{}), http.StatusSeeOther)
	status("a stopped link", nobody.do(http.MethodGet, stopped, nil), http.StatusNotFound)
	expired := link()
	if _, err := pool.Exec(ctx, `UPDATE owner_questionnaires SET expires_at = now() - interval '1 minute' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	status("an expired link", nobody.do(http.MethodPost, expired, answers), http.StatusNotFound)
	if n := len(mails.messages()); n != 1 {
		t.Errorf("%d notices", n)
	}
	if dir := os.Getenv("QUESTION_PAGES"); dir != "" {
		os.WriteFile(dir+"/questions.html", []byte(nobody.page(link())), 0o644)
		os.WriteFile(dir+"/admin.html", []byte(founder.page(admin)), 0o644)
		os.WriteFile(dir+"/answers.html", []byte(founder.page(admin+"/"+q)), 0o644)
		os.WriteFile(dir+"/setup.html", []byte(page), 0o644)
	}
}
