package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// staffPost is browser.do for a POST to the staff pages and the claim page,
// which also demand the browser's own same-origin mark (Sec-Fetch-Site).
func staffPost(b *browser, path string, form url.Values) *httptest.ResponseRecorder {
	b.t.Helper()
	req := httptest.NewRequest(http.MethodPost, "https://app.test"+path, strings.NewReader(form.Encode()))
	for name, value := range b.cookies {
		req.AddCookie(&http.Cookie{Name: name, Value: value})
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "https://app.test")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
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

// TestPlatformAdminWithoutBusiness drives the real router as AumKeeper
// staff whose account owns no business (#889): a dedicated administrator
// address such as the one in ADMIN_EMAILS.
//
// It checks that the account reaches every staff page, lands on them after
// sign-in, and can take a customer store from creation through private
// preview and invitation to a single-use owner claim, without ever gaining
// a business itself. It also checks that nobody else gains anything: a
// person with no business who is not staff is still sent to set one up, a
// merchant still gets 404, and taking an address out of ADMIN_EMAILS ends
// its staff access while it keeps owning its business.
func TestPlatformAdminWithoutBusiness(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	const (
		staffEmail      = "staff@platform.test"
		ownerStaffEmail = "owner-and-staff@platform.test"
	)
	// Spaces and capitals, as someone might type the secret.
	t.Setenv("ADMIN_EMAILS", " Staff@Platform.test , "+ownerStaffEmail)
	t.Setenv("BASE_URL", "https://app.test")
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_platform_admin")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	count := func(sql string, args ...any) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	accounts := repository.NewAccountRepository(repository.New(pool))
	user := func(email string) domain.User {
		t.Helper()
		u, err := accounts.UpsertUser(ctx, email)
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	ownerStaff := newAccount(t, ctx, pool, ownerStaffEmail) // staff who also owns a business
	visitor := user("visitor@elsewhere.test")               // no business, not staff
	merchant := newAccount(t, ctx, pool, "merchant@elsewhere.test")

	mailer := &captureMailer{}
	renderer := render.NewRenderer(loadTemplates(t), false)
	app := secureHandler(buildRoutesWithMailer(renderer, pool, mailer), false)
	sessions := 0
	signedIn := func(u domain.User, app http.Handler) *browser {
		t.Helper()
		sessions++
		raw := sha256.Sum256([]byte(u.Email + "platform" + strconv.Itoa(sessions)))
		token := base64.RawURLEncoding.EncodeToString(raw[:])
		hash := sha256.Sum256([]byte(token))
		if err := accounts.CreateSession(ctx, u.ID, hash[:], time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return &browser{t: t, app: app, cookies: map[string]string{handlers.SessionCookie: token}}
	}
	ownerStaffB := signedIn(ownerStaff.User, app)
	visitorB, merchantB := signedIn(visitor, app), signedIn(merchant.User, app)

	// outcome is a status code ("200"), or "->" and the redirect target.
	outcome := func(rec *httptest.ResponseRecorder) string {
		if rec.Code == http.StatusSeeOther || rec.Code == http.StatusFound {
			return "->" + rec.Header().Get("Location")
		}
		return strconv.Itoa(rec.Code)
	}

	// A new administrator address signs in for the first time the way
	// anyone does, by the link emailed to it, and lands on the staff pages
	// instead of workspace setup.
	staffB := &browser{t: t, app: app, cookies: map[string]string{}}
	if got := outcome(staffB.do(http.MethodPost, "/auth/start", url.Values{"email": {"Staff@Platform.test"}})); got != "->/auth/check-email?email=staff%40platform.test" {
		t.Fatalf("sign-in start: got %s", got)
	}
	if len(mailer.sent) != 1 || mailer.sent[0].To != staffEmail {
		t.Fatalf("sign-in email: %d sent, want one to %s", len(mailer.sent), staffEmail)
	}
	link := regexp.MustCompile(`https://app\.test/auth/verify\?token=(\S+)`).FindStringSubmatch(mailer.sent[0].Body)
	if link == nil {
		t.Fatal("the sign-in email has no link")
	}
	if got := outcome(staffB.do(http.MethodPost, "/auth/verify", url.Values{"token": {link[1]}})); got != "->/admin" {
		t.Fatalf("first sign-in of an administrator with no business: got %s, want ->/admin", got)
	}
	mailer.sent = nil
	staff := user(staffEmail) // the account that sign-in created
	if n := count(`SELECT count(*) FROM workspace_members WHERE user_id = $1`, staff.ID); n != 0 {
		t.Fatalf("signing in gave the staff account %d businesses, want none", n)
	}
	get := func(who string, b *browser, path, want string) string {
		t.Helper()
		rec := b.do(http.MethodGet, path, nil)
		if got := outcome(rec); got != want {
			t.Errorf("%s GET %s: got %s, want %s", who, path, got, want)
		}
		return rec.Body.String()
	}
	staffPages := []string{"/admin", "/admin/users", "/admin/growth", "/admin/ai-economics", "/admin/hq", "/admin/businesses.csv", "/admin/stores/live.json", "/admin/billing",
		"/admin/pricing-notice", "/admin/feedback", "/admin/prospects", "/admin/success"}

	// Staff with no business: every staff page opens.
	for _, path := range staffPages {
		get("staff without a business", staffB, path, "200")
	}
	// They land on the staff pages, not on workspace setup, and no merchant
	// page opens for them (those need a business).
	for _, path := range []string{"/", "/dashboard", "/products", "/billing", "/team"} {
		get("staff without a business", staffB, path, "->/admin")
	}
	// The overview says how many administrator addresses are configured
	// (a count, so a change can be checked without listing them) and links
	// to the customer stores.
	overview := get("staff without a business", staffB, "/admin", "200")
	if !strings.Contains(overview, "(ADMIN_EMAILS): 2.") || !strings.Contains(overview, `href="/admin/prospects"`) {
		t.Error("the overview should count the administrator addresses and link to the customer stores")
	}
	// Headquarters (#1144) is the platform plane. To staff who belong to no
	// business it names no business and offers none to open. To staff who
	// own one it names that business only, as the one thing this account
	// can open. (newAccount names a business after its owner's email.)
	hqPage := get("staff without a business", staffB, "/admin/hq", "200")
	if !strings.Contains(hqPage, "<h1>Headquarters</h1>") || !strings.Contains(hqPage, "belongs to no business") || strings.Contains(hqPage, `href="/dashboard"`) {
		t.Error("Headquarters should tell staff with no business that the account opens no business")
	}
	for _, business := range []string{ownerStaffEmail, "merchant@elsewhere.test"} {
		if strings.Contains(hqPage, business) {
			t.Errorf("Headquarters shows staff with no business the business %q", business)
		}
	}
	if !strings.Contains(overview, `href="/admin/hq"`) {
		t.Error("the overview should link to Headquarters")
	}
	ownHQ := get("staff who own a business", ownerStaffB, "/admin/hq", "200")
	if !strings.Contains(ownHQ, `<a href="/dashboard">Open `+ownerStaffEmail+`</a>`) {
		t.Error("Headquarters should offer staff who own a business that business, and say so")
	}
	if strings.Contains(ownHQ, "merchant@elsewhere.test") || strings.Contains(hqPage, "<form") || strings.Contains(ownHQ, "<form") {
		t.Error("Headquarters shows another business, or has something to submit")
	}
	get("signed out", &browser{t: t, app: app, cookies: map[string]string{}}, "/admin/hq", "->/?err=signin")
	get("signed out", &browser{t: t, app: app, cookies: map[string]string{}}, "/admin/success", "->/?err=signin")
	// Workspace setup still opens if they ask for it, and says what it is.
	if page := get("staff without a business", staffB, "/onboarding", "200"); !strings.Contains(page, "Open platform administration") {
		t.Error("workspace setup should point staff to the staff pages")
	}

	// Someone with no business who is not staff: sent to set one up, as
	// before, from every staff page; setup shows them no staff link.
	for _, path := range append([]string{"/"}, staffPages...) {
		get("visitor without a business", visitorB, path, "->/onboarding")
	}
	if page := get("visitor without a business", visitorB, "/onboarding", "200"); strings.Contains(page, `href="/admin`) {
		t.Error("workspace setup links a non-staff visitor to the staff pages")
	}
	// A merchant: 404 on every staff page, and no link to them.
	for _, path := range staffPages {
		get("merchant", merchantB, path, "404")
	}
	for _, path := range []string{"/dashboard", "/products"} {
		if page := get("merchant", merchantB, path, "200"); strings.Contains(page, `href="/admin`) {
			t.Errorf("merchant %s links to the staff pages", path)
		}
	}
	// Staff who also own a business keep it, and its menus link to the
	// staff pages.
	for _, path := range []string{"/dashboard", "/products"} {
		if page := get("staff who own a business", ownerStaffB, path, "200"); !strings.Contains(page, `href="/admin/prospects"`) {
			t.Errorf("staff who own a business: %s has no link to the customer stores", path)
		}
	}
	get("staff who own a business", ownerStaffB, "/", "->/dashboard")
	get("staff who own a business", ownerStaffB, "/admin/prospects", "200")

	// A visitor and a merchant cannot create a store.
	form := url.Values{"name": {"Corner Bakery"}, "address": {"1 Main St, Picayune, MS"}, "timezone": {"America/Chicago"}, "category": {"Bakery"}}
	if got := outcome(staffPost(visitorB, "/admin/prospects", form)); got != "->/onboarding" {
		t.Errorf("visitor POST /admin/prospects: got %s, want ->/onboarding", got)
	}
	if got := outcome(staffPost(merchantB, "/admin/prospects", form)); got != "404" {
		t.Errorf("merchant POST /admin/prospects: got %s, want 404", got)
	}
	if n := count(`SELECT count(*) FROM workspaces WHERE unclaimed`); n != 0 {
		t.Fatalf("someone who is not staff created %d unclaimed businesses", n)
	}

	// Staff create a customer store: private, unclaimed, with no member.
	rec := staffPost(staffB, "/admin/prospects", form)
	created, ok := strings.CutPrefix(outcome(rec), "->/admin/prospects?msg=created-")
	if !ok {
		t.Fatalf("create: got %s", outcome(rec))
	}
	store, err := strconv.Atoi(created)
	if err != nil {
		t.Fatalf("create: no id in %q", outcome(rec))
	}
	base := "/admin/prospects/" + created
	if n := count(`SELECT count(*) FROM workspaces WHERE id = $1 AND unclaimed`, store); n != 1 {
		t.Fatal("the store was not created as an unclaimed business")
	}
	if n := count(`SELECT count(*) FROM workspace_members WHERE workspace_id = $1`, store); n != 0 {
		t.Fatalf("a new customer store has %d members, want none", n)
	}
	// Preview and edit are open to staff only, and are not indexed.
	preview := staffB.do(http.MethodGet, base+"/preview", nil)
	if preview.Code != http.StatusOK || !strings.Contains(preview.Body.String(), "Corner Bakery") {
		t.Fatalf("private preview: got %d", preview.Code)
	}
	if h := preview.Header().Get("X-Robots-Tag"); !strings.Contains(h, "noindex") {
		t.Errorf("private preview X-Robots-Tag = %q, want noindex", h)
	}
	get("staff without a business", staffB, base+"/edit", "200")
	get("staff who own a business", ownerStaffB, base+"/preview", "200")
	get("merchant", merchantB, base+"/preview", "404")
	get("visitor without a business", visitorB, base+"/preview", "->/onboarding")
	get("signed out", &browser{t: t, app: app, cookies: map[string]string{}}, base+"/preview", "->/?err=signin")

	// Hand over: the invitation goes by email to the owner only.
	const ownerEmail = "owner@cornerbakery.test"
	if got := outcome(staffPost(staffB, base+"/claim", url.Values{"email": {ownerEmail}})); got != "400" {
		t.Errorf("invitation without the confirmation tick: got %s, want 400", got)
	}
	if len(mailer.sent) != 0 {
		t.Fatalf("an unconfirmed invitation sent %d emails", len(mailer.sent))
	}
	if got := outcome(staffPost(staffB, base+"/claim", url.Values{"email": {ownerEmail}, "confirm": {"yes"}})); got != "->"+base+"/edit?msg=claim-email-sent" {
		t.Fatalf("invitation: got %s", got)
	}
	if len(mailer.sent) != 1 || mailer.sent[0].To != ownerEmail {
		t.Fatalf("invitation email: %d sent, want one to the owner", len(mailer.sent))
	}
	m := regexp.MustCompile(`https://app\.test/claim/([A-Za-z0-9_-]{43})`).FindStringSubmatch(mailer.sent[0].Body)
	if m == nil {
		t.Fatal("the invitation email has no claim link")
	}
	claim := "/claim/" + m[1]
	if page := get("staff without a business", staffB, base+"/edit", "200"); strings.Contains(page, m[1]) {
		t.Error("the staff page shows the claim link")
	}

	// The owner opens the link (nothing changes), confirms, and owns the
	// store. The link works once.
	ownerB := &browser{t: t, app: app, cookies: map[string]string{}}
	get("owner", ownerB, claim, "200")
	if n := count(`SELECT count(*) FROM workspaces WHERE id = $1 AND unclaimed`, store); n != 1 {
		t.Fatal("opening the claim link changed the store")
	}
	if got := outcome(staffPost(ownerB, claim, nil)); got != "->/dashboard?joined=1" {
		t.Fatalf("claim: got %s", got)
	}
	if n := count(`SELECT count(*) FROM workspace_members m JOIN users u ON u.id = m.user_id
		WHERE m.workspace_id = $1 AND m.role = 'owner' AND u.email = $2`, store, ownerEmail); n != 1 {
		t.Fatal("the owner does not own the claimed store")
	}
	if n := count(`SELECT count(*) FROM workspace_members WHERE workspace_id = $1`, store); n != 1 {
		t.Fatalf("the claimed store has %d members, want only its owner", n)
	}
	if n := count(`SELECT count(*) FROM workspaces WHERE id = $1 AND NOT unclaimed AND name = 'Corner Bakery'`, store); n != 1 {
		t.Fatal("the claimed store lost its details")
	}
	if page := get("owner", ownerB, "/dashboard", "200"); strings.Contains(page, `href="/admin`) {
		t.Error("the new owner's dashboard links to the staff pages")
	}
	get("owner", ownerB, "/admin/prospects", "404")
	if got := outcome(staffPost(&browser{t: t, app: app, cookies: map[string]string{}}, claim, nil)); got != "404" {
		t.Errorf("a used claim link: got %s, want 404", got)
	}
	// Once claimed it is the owner's: staff lose the preview and the edit
	// page, and still have no business of their own.
	get("staff without a business", staffB, base+"/preview", "404")
	get("staff without a business", staffB, base+"/edit", "404")
	if n := count(`SELECT count(*) FROM workspace_members WHERE user_id = $1`, staff.ID); n != 0 {
		t.Fatalf("the staff account joined %d businesses, want none", n)
	}
	get("staff without a business", staffB, "/dashboard", "->/admin")

	// Changing the administrator: with the old address taken out of
	// ADMIN_EMAILS, its staff access ends at once, and it still owns and
	// runs its business. The remaining address is unaffected.
	t.Setenv("ADMIN_EMAILS", staffEmail)
	after := secureHandler(buildRoutesWithMailer(renderer, pool, mailer), false)
	formerB, staffAfterB := signedIn(ownerStaff.User, after), signedIn(staff, after)
	for _, path := range staffPages {
		get("former staff", formerB, path, "404")
		get("remaining staff", staffAfterB, path, "200")
	}
	if page := get("former staff", formerB, "/dashboard", "200"); strings.Contains(page, `href="/admin`) {
		t.Error("former staff still see the staff links")
	}
	if n := count(`SELECT count(*) FROM workspace_members WHERE workspace_id = $1 AND user_id = $2 AND role = 'owner'`,
		ownerStaff.Workspace.ID, ownerStaff.User.ID); n != 1 {
		t.Fatal("removing an address from ADMIN_EMAILS changed who owns its business")
	}
	if page := get("remaining staff", staffAfterB, "/admin", "200"); !strings.Contains(page, "(ADMIN_EMAILS): 1.") {
		t.Error("the overview should count one administrator address after the change")
	}
}
