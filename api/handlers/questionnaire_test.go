package handlers

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"html"
	"image"
	"image/color"
	"image/jpeg"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/mail"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

type askEnv struct {
	*delegEnv
	t   *testing.T
	mux *http.ServeMux
	id  int64
	key string
}

var askLinkRE = regexp.MustCompile(`/answers\?k=([\w-]{43})`)

func newAskEnv(t *testing.T) *askEnv {
	t.Helper()
	e := &askEnv{delegEnv: newDelegEnv(t), t: t, mux: http.NewServeMux()}
	if _, err := e.pool.Exec(e.ctx, `UPDATE storefronts SET enabled=TRUE, display_name='Fuel Stop', pickup_address='1 Main RdAnytown', public_phone='', pickup_prep_minutes=0 WHERE workspace_id=$1`, e.ws); err != nil {
		t.Fatal(err)
	}
	pub := NewQuestionnaireHandler(e.pool, true)
	for _, p := range []string{"GET /answers", "POST /answers/save", "POST /answers/file", "POST /answers/file/remove", "POST /answers/send", "POST /answers/reopen"} {
		e.mux.Handle(p, pub)
	}
	owner := NewQuestionnaireOwnerHandler(e.pool, true)
	e.mux.Handle("GET /online-store/answers", owner)
	e.mux.Handle("POST /online-store/answers", owner)
	e.mux.Handle("GET /online-store/answers/file/{id}", owner)
	admin := NewQuestionnaireAdminHandler(e.pool, func(m string) bool { return m == prospectAdmin }, "https://x.test")
	for _, p := range []string{"GET /admin/questionnaires", "POST /admin/questionnaires", "GET /admin/questionnaires/{id}", "GET /admin/questionnaires/{id}/file/{file}",
		"POST /admin/questionnaires/{id}/link", "POST /admin/questionnaires/{id}/stop", "POST /admin/questionnaires/{id}/prepare"} {
		e.mux.Handle(p, admin)
	}
	w := prospectDo(e.mux, prospectAdmin, "POST", "/admin/questionnaires", url.Values{"business": {fmt.Sprint(e.ws)}, "template": {"gas-kitchen"}})
	m := askLinkRE.FindStringSubmatch(w.Body.String())
	if w.Code != http.StatusCreated || m == nil {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	e.key = m[1]
	if err := e.pool.QueryRow(e.ctx, `SELECT id FROM owner_questionnaires WHERE workspace_id=$1`, e.ws).Scan(&e.id); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *askEnv) as(key, method, path string, form url.Values) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: questionnaireCookie, Value: key})
	w := httptest.NewRecorder()
	e.mux.ServeHTTP(w, req)
	return w
}

func (e *askEnv) save(question, do string, more ...string) int {
	f := url.Values{"id": {fmt.Sprint(e.id)}, "question": {question}, "do": {do}}
	for i := 0; i < len(more); i += 2 {
		f.Set(more[i], more[i+1])
	}
	return e.as(e.key, "POST", "/answers/save", f).Code
}

func (e *askEnv) answer(question string) (state, answer string) {
	e.t.Helper()
	if err := e.pool.QueryRow(e.ctx, `SELECT state, answer FROM owner_questionnaire_answers WHERE questionnaire_id=$1 AND question=$2`, e.id, question).Scan(&state, &answer); err != nil {
		e.t.Fatal(err)
	}
	return state, answer
}

func (e *askEnv) store() (s string) {
	e.t.Helper()
	if err := e.pool.QueryRow(e.ctx, `SELECT to_jsonb(s)::text || (SELECT COALESCE(string_agg(h::text, ''), '') FROM storefront_pickup_hours h WHERE h.workspace_id=s.workspace_id) || w.sales_tax_rate
		FROM storefronts s JOIN workspaces w ON w.id=s.workspace_id WHERE s.workspace_id=$1`, e.ws).Scan(&s); err != nil {
		e.t.Fatal(err)
	}
	return s
}

func (e *askEnv) ownerDo(acct domain.Account, method, path string, form url.Values) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	w := httptest.NewRecorder()
	e.mux.ServeHTTP(w, req.WithContext(WithAccount(req.Context(), acct)))
	return w
}

func (e *askEnv) upload(question, kind string, data []byte) *httptest.ResponseRecorder {
	var b bytes.Buffer
	m := multipart.NewWriter(&b)
	for k, v := range map[string]string{"id": fmt.Sprint(e.id), "question": question, "kind": kind} {
		_ = m.WriteField(k, v)
	}
	f, _ := m.CreateFormFile("file", "../../x.jpg")
	_, _ = f.Write(data)
	m.Close()
	req := httptest.NewRequest("POST", "/answers/file", &b)
	req.Header.Set("Content-Type", m.FormDataContentType())
	req.AddCookie(&http.Cookie{Name: questionnaireCookie, Value: e.key})
	w := httptest.NewRecorder()
	e.mux.ServeHTTP(w, req)
	return w
}

// sidewaysPhoto is a 40x20 JPEG, red on the left, with an EXIF block that
// says "turn right" and holds the text GPS-SECRET.
func sidewaysPhoto(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 40, 20))
	for y := range 20 {
		for x := range 40 {
			c := color.RGBA{0, 0, 255, 255}
			if x < 20 {
				c = color.RGBA{255, 0, 0, 255}
			}
			img.Set(x, y, c)
		}
	}
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, nil); err != nil {
		t.Fatal(err)
	}
	tiff := []byte("MM\x00\x2a\x00\x00\x00\x08\x00\x01\x01\x12\x00\x03\x00\x00\x00\x01\x00\x06\x00\x00\x00\x00\x00\x00GPS-SECRET")
	seg := append([]byte("Exif\x00\x00"), tiff...)
	head := []byte{0xFF, 0xD8, 0xFF, 0xE1, 0, 0}
	binary.BigEndian.PutUint16(head[4:], uint16(len(seg)+2))
	return append(append(head, seg...), b.Bytes()[2:]...)
}

func TestQuestionnaireFromLinkToStore(t *testing.T) {
	e := newAskEnv(t)
	before := e.store()

	// The link sets a private cookie and leaves the address bar.
	w := e.as("", "GET", "/answers?k="+e.key, nil)
	c := w.Header().Get("Set-Cookie")
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/answers" || !strings.Contains(c, "HttpOnly") || !strings.Contains(c, "Secure") || !strings.Contains(c, "SameSite=Lax") || !strings.Contains(c, "Path=/answers") {
		t.Fatalf("open: %d %q %q", w.Code, w.Header().Get("Location"), c)
	}
	page := e.as(e.key, "GET", "/answers", nil)
	body := page.Body.String()
	for _, want := range []string{"Set up Fuel Stop", "0 of 12 answered", "1 Main RdAnytown", "20 minutes"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if n := strings.Count(body, `class="commerce-card ask-card`); n != 12 {
		t.Errorf("%d questions, want 12", n)
	}
	if strings.Contains(body, e.key) || page.Header().Get("Referrer-Policy") != "same-origin" || w.Header().Get("Referrer-Policy") != "no-referrer" || page.Header().Get("Cache-Control") != "no-store" {
		t.Error("the page repeats its key, or may be cached or sent on")
	}

	// Confirmed, corrected, given and unsure stay apart.
	if code := e.save("name", "confirm", "shown", "Fuel Stop"); code != http.StatusSeeOther {
		t.Fatalf("confirm: %d", code)
	}
	e.save("address", "save", "answer", "1 Main Rd\r\nAnytown")
	e.save("phone", "save", "answer", "(318) 555-0100")
	e.save("tax", "unsure")
	e.save("hours", "save", "all-opens", "05:00", "all-closes", "20:00")
	e.save("prep", "confirm", "shown", "20")
	e.save("delivery", "no")
	for q, want := range map[string]string{"name": "confirmed", "address": "corrected", "phone": "answered", "tax": "unsure", "prep": "confirmed", "delivery": "answered", "brand": "open", "hours": "answered"} {
		if got, _ := e.answer(q); got != want {
			t.Errorf("%s is %q, want %q", q, got, want)
		}
	}
	if _, err := e.pool.Exec(e.ctx, `UPDATE owner_questionnaire_answers SET known=E'Fuel\nStop' WHERE questionnaire_id=$1 AND question='products'`, e.id); err != nil {
		t.Fatal(err)
	}
	if code := e.save("products", "confirm", "shown", "Fuel\r\nStop"); code != http.StatusSeeOther { // as a browser sends it
		t.Errorf("confirmed two lines: %d", code)
	}
	if code := e.save("name", "confirm", "shown", "Something else"); code != http.StatusConflict {
		t.Errorf("confirmed what was not shown: %d", code)
	}
	for q, bad := range map[string]string{"phone": "call me", "tax": "300", "prep": "0", "name": strings.Repeat("a", 121), "brand": "maybe"} {
		if code := e.save(q, "save", "answer", bad); code != http.StatusUnprocessableEntity {
			t.Errorf("%s took %q: %d", q, bad, code)
		}
	}

	// A photo is stored upright and without the camera's details.
	photo := sidewaysPhoto(t)
	if w := e.upload("logo", "logo", photo); w.Code != http.StatusSeeOther {
		t.Fatalf("upload: %d %s", w.Code, w.Body)
	}
	e.upload("logo", "logo", photo) // the same one again
	var stored []byte
	var logo int64
	var n int
	if err := e.pool.QueryRow(e.ctx, `SELECT max(id), count(*), (array_agg(data))[1] FROM owner_questionnaire_files WHERE workspace_id=$1`, e.ws).Scan(&logo, &n, &stored); err != nil || n != 1 {
		t.Fatalf("files = %d, %v", n, err)
	}
	img, err := jpeg.Decode(bytes.NewReader(stored))
	if err != nil || bytes.Contains(stored, []byte("GPS-SECRET")) || img.Bounds().Dx() != 20 || img.Bounds().Dy() != 40 {
		t.Fatalf("stored photo: %v, %v", img.Bounds(), err)
	}
	if r, _, b, _ := img.At(10, 5).RGBA(); r < b {
		t.Error("the photo was turned the wrong way")
	}
	for name, bad := range map[string][]byte{"svg": []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`), "html": []byte("<html><script>"), "pdf as a logo": []byte("%PDF-1.4 x")} {
		if w := e.upload("logo", "logo", bad); w.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
	if w := e.upload("menu", "logo", photo); w.Code != http.StatusUnprocessableEntity {
		t.Errorf("a kind the question doesn't take: %d", w.Code)
	}

	// Sending needs a name and consent, and tells the team once.
	id := fmt.Sprint(e.id)
	if w := e.as(e.key, "POST", "/answers/send", url.Values{"id": {id}, "name": {"Sam"}}); w.Code != http.StatusBadRequest {
		t.Errorf("sent without consent: %d", w.Code)
	}
	for range 2 {
		if w := e.as(e.key, "POST", "/answers/send", url.Values{"id": {id}, "name": {"Sam"}, "consent": {"yes"}}); w.Code != http.StatusSeeOther {
			t.Fatalf("send: %d", w.Code)
		}
	}
	if code := e.save("phone", "save", "answer", "318 555 0199"); code != http.StatusConflict {
		t.Errorf("changed after sending: %d", code)
	}
	if e.store() != before {
		t.Fatal("the link changed the store before the owner approved")
	}

	// The owner sees both values and applies only what they tick.
	if b := e.ownerDo(e.owner, "GET", "/online-store/answers", nil).Body.String(); !strings.Contains(b, "On your store now: 1 Main RdAnytown") || !strings.Contains(b, "Every day, 5:00 AM to 8:00 PM") {
		t.Error("owner page must show the new answer beside what is on the store")
	}
	use := e.shownNow()
	use["use"] = []string{"address", "hours", "prep"}
	use.Set("value-address", "1 Main Rd\r\nAnytown") // as a browser sends it
	use.Set("value-hours", "stale")
	if w := e.ownerDo(e.owner, "POST", "/online-store/answers", use); w.Code != http.StatusConflict || e.store() != before {
		t.Fatalf("an answer the owner didn't see: %d, or half was saved", w.Code)
	}
	var hours string
	_, hours = e.answer("hours")
	use.Set("value-hours", hours)
	use.Set("logo", fmt.Sprint(logo))
	if w := e.ownerDo(e.owner, "POST", "/online-store/answers", use); w.Code != http.StatusSeeOther {
		t.Fatalf("apply: %d %s", w.Code, w.Body)
	}
	s, err := repository.OwnerStorefront(e.ctx, e.pool, e.ws)
	if err != nil || s.PickupAddress != "1 Main Rd\nAnytown" || s.PublicPhone != "" || !s.HasLogo {
		t.Fatalf("store = %+v, %v", s, err)
	}
	if facts, err := repository.StoreFacts(e.ctx, e.pool, e.ws); err != nil || facts["hours"] != hours || facts["prep"] != "20" {
		t.Errorf("store = %v, %v", facts, err)
	}
	if w := e.ownerDo(e.owner, "POST", "/online-store/answers", use); w.Code != http.StatusConflict {
		t.Errorf("the same form again: %d", w.Code)
	}
	for _, never := range []string{"tax", "delivery", "brand", "open24", "products"} {
		if w := e.ownerDo(e.owner, "POST", "/online-store/answers", url.Values{"use": {never}, "value-" + never: {"no"}}); w.Code != http.StatusNotFound {
			t.Errorf("%s can be put on the store: %d", never, w.Code)
		}
	}
	if w := e.as(e.key, "POST", "/answers/reopen", url.Values{"id": {id}}); w.Code != http.StatusConflict {
		t.Errorf("reopened after the store used it: %d", w.Code)
	}
}

var askHiddenRE = regexp.MustCompile(`<input type="hidden" name="((?:value|now)-\w+)" value="([^"]*)">`)

// shownNow is what the owner's page would post: every answer, and what the
// store had when the page was made.
func (e *askEnv) shownNow() url.Values {
	f := url.Values{}
	for _, m := range askHiddenRE.FindAllStringSubmatch(e.ownerDo(e.owner, "GET", "/online-store/answers", nil).Body.String(), -1) {
		f.Set(m[1], html.UnescapeString(m[2]))
	}
	return f
}

func (e *askEnv) send() int {
	return e.as(e.key, "POST", "/answers/send", url.Values{"id": {fmt.Sprint(e.id)}, "name": {"Sam"}, "consent": {"yes"}}).Code
}

// Nothing the owner changed on the store after opening the page is
// overwritten unseen.
func TestQuestionnaireKeepsLaterStoreChanges(t *testing.T) {
	e := newAskEnv(t)
	e.save("address", "save", "answer", "1 Main Rd, Anytown")
	e.upload("logo", "logo", sidewaysPhoto(t))
	e.send()
	form := e.shownNow()
	form.Set("use", "address")
	if _, err := e.pool.Exec(e.ctx, `UPDATE storefronts SET pickup_address='99 New Address' WHERE workspace_id=$1`, e.ws); err != nil {
		t.Fatal(err)
	}
	before := e.store()
	w := e.ownerDo(e.owner, "POST", "/online-store/answers", form)
	if w.Code != http.StatusConflict || e.store() != before || !strings.Contains(w.Body.String(), "On your store now: 99 New Address") {
		t.Fatalf("overwrote a newer address: %d", w.Code)
	}
	form = e.shownNow()
	form.Set("use", "address")
	if w := e.ownerDo(e.owner, "POST", "/online-store/answers", form); w.Code != http.StatusSeeOther {
		t.Fatalf("after looking again: %d", w.Code)
	}

	// The logo too.
	var logo int64
	if err := e.pool.QueryRow(e.ctx, `SELECT id FROM owner_questionnaire_files WHERE workspace_id=$1`, e.ws).Scan(&logo); err != nil {
		t.Fatal(err)
	}
	form = e.shownNow()
	form.Set("logo", fmt.Sprint(logo))
	if err := repository.SaveStorefrontBrand(e.ctx, e.pool, e.ws, "logo", domain.ProductImage{Data: []byte("newer"), ContentType: "image/png"}); err != nil {
		t.Fatal(err)
	}
	if w := e.ownerDo(e.owner, "POST", "/online-store/answers", form); w.Code != http.StatusConflict {
		t.Errorf("overwrote a newer logo: %d", w.Code)
	}
}

// A logo sent before "I don't have any" isn't offered.
func TestQuestionnaireWithdrawnLogo(t *testing.T) {
	e := newAskEnv(t)
	e.upload("logo", "logo", sidewaysPhoto(t))
	e.save("logo", "none")
	e.send()
	if b := e.ownerDo(e.owner, "GET", "/online-store/answers", nil).Body.String(); strings.Contains(b, "Use this logo") {
		t.Error("offers a logo the owner took back")
	}
}

type askMail struct {
	down bool
	sent []mail.Message
}

func (m *askMail) Send(_ context.Context, msg mail.Message) error {
	if m.down {
		return errors.New("mail is down")
	}
	m.sent = append(m.sent, msg)
	return nil
}

// The team hears once, a failed email is tried again, and sending over and
// over doesn't fill their inbox.
func TestQuestionnaireTellsTheTeam(t *testing.T) {
	e := newAskEnv(t)
	e.save("phone", "save", "answer", "(318) 555-0100")
	box := &askMail{down: true}
	m := &QuestionnaireMailer{Pool: e.pool, Mail: box, To: "team@x.test", BaseURL: "https://x.test"}
	mine := func(now time.Time) (n int) {
		t.Helper()
		box.sent = nil
		if _, err := m.RunOnce(e.ctx, now); err != nil {
			t.Fatal(err)
		}
		for _, s := range box.sent {
			if strings.Contains(s.Body, fmt.Sprintf("/admin/questionnaires/%d\n", e.id)) {
				n++
				if strings.Contains(s.Body, "555-0100") {
					t.Error("the email holds an answer")
				}
			}
		}
		return n
	}
	now := time.Now()
	e.send()
	now = now.Add(time.Minute)
	mine(now) // fails
	box.down = false
	if n := mine(now.Add(time.Minute)); n != 0 {
		t.Errorf("sent %d while another machine may still be sending it", n)
	}
	now = now.Add(6 * time.Minute)
	if n := mine(now); n != 1 {
		t.Fatalf("after mail came back: %d emails, want 1", n)
	}
	if n := mine(now.Add(24 * time.Hour)); n != 0 {
		t.Errorf("told again: %d", n)
	}
	for range 5 {
		if w := e.as(e.key, "POST", "/answers/reopen", url.Values{"id": {fmt.Sprint(e.id)}}); w.Code != http.StatusSeeOther {
			t.Fatalf("reopen: %d", w.Code)
		}
		e.send()
	}
	if n := mine(now.Add(30 * time.Minute)); n != 0 {
		t.Errorf("a second email within the hour: %d", n)
	}
	if n := mine(now.Add(2 * time.Hour)); n != 1 {
		t.Errorf("the new answers: %d emails, want 1", n)
	}
}

type askCounter struct{ n int }

func (c *askCounter) Read(p []byte) (int, error) { c.n += len(p); return len(p), nil }

// Without a working link nothing of an upload is read.
func TestQuestionnaireUploadNeedsLink(t *testing.T) {
	e := newAskEnv(t)
	body := &askCounter{}
	req := httptest.NewRequest("POST", "/answers/file", body)
	req.Header.Set("Content-Type", "multipart/form-data; boundary=x")
	w := httptest.NewRecorder()
	e.mux.ServeHTTP(w, req)
	if w.Code != http.StatusNotFound || body.n != 0 {
		t.Errorf("no link: %d after reading %d bytes", w.Code, body.n)
	}
}

// A day open twice keeps both times when one is changed.
func TestQuestionnaireSplitHours(t *testing.T) {
	e := newAskEnv(t)
	if _, err := e.pool.Exec(e.ctx, `UPDATE owner_questionnaire_answers SET known='1=660-840;1=1020-1260;2=660-1260' WHERE questionnaire_id=$1 AND question='hours'`, e.id); err != nil {
		t.Fatal(err)
	}
	b := e.as(e.key, "GET", "/answers", nil).Body.String()
	for _, want := range []string{`name="opens-1" value="11:00"`, `name="opens-1-2" value="17:00"`, `name="closes-1-2" value="21:00"`} {
		if !strings.Contains(b, want) {
			t.Errorf("page lacks %s", want)
		}
	}
	day := []string{"opens-1", "11:00", "closes-1", "14:00", "opens-1-2", "17:00", "closes-1-2", "22:00", "opens-2", "11:00", "closes-2", "21:00"}
	if code := e.save("hours", "save", day...); code != http.StatusSeeOther {
		t.Fatalf("save: %d", code)
	}
	if _, got := e.answer("hours"); got != "1=660-840;1=1020-1320;2=660-1260" {
		t.Errorf("hours = %q", got)
	}
	day[5] = "13:00" // the evening now begins during lunch
	if code := e.save("hours", "save", day...); code != http.StatusUnprocessableEntity {
		t.Errorf("overlapping times: %d", code)
	}
}

func TestQuestionnaireWhoCanDoWhat(t *testing.T) {
	a, b := newAskEnv(t), newAskEnv(t)
	if w := a.upload("menu", "menu", []byte("%PDF-1.4\n1 0 obj")); w.Code != http.StatusSeeOther {
		t.Fatalf("pdf menu: %d", w.Code)
	}
	var file int64
	if err := a.pool.QueryRow(a.ctx, `SELECT id FROM owner_questionnaire_files WHERE workspace_id=$1`, a.ws).Scan(&file); err != nil {
		t.Fatal(err)
	}

	// A page from business A sent with business B's link writes to neither.
	w := a.as(b.key, "POST", "/answers/save", url.Values{"id": {fmt.Sprint(a.id)}, "question": {"products"}, "do": {"save"}, "answer": {"mixed up"}})
	if sa, _ := a.answer("products"); w.Code != http.StatusNotFound || sa != "open" {
		t.Errorf("crossed links: %d, %s", w.Code, sa)
	}
	if sb, _ := b.answer("products"); sb != "open" {
		t.Error("crossed links wrote to the other business")
	}
	if w := b.as(b.key, "POST", "/answers/file/remove", url.Values{"id": {fmt.Sprint(b.id)}, "question": {"menu"}, "file": {fmt.Sprint(file)}}); w.Code != http.StatusSeeOther {
		t.Errorf("remove: %d", w.Code)
	}

	// Files: this business's owner and staff only, never the link.
	path := "/online-store/answers/file/" + fmt.Sprint(file)
	if w := a.ownerDo(a.owner, "GET", path, nil); w.Code != http.StatusOK || w.Header().Get("Content-Disposition") == "" || w.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("owner's file: %d %v", w.Code, w.Header())
	}
	manager := a.owner
	manager.Role = domain.RoleAdmin
	for who, acct := range map[string]domain.Account{"another owner": b.owner, "not the owner": manager} {
		if w := a.ownerDo(acct, "GET", path, nil); w.Code != http.StatusNotFound {
			t.Errorf("%s opened the file: %d", who, w.Code)
		}
	}
	if w := prospectDo(a.mux, prospectAdmin, "GET", fmt.Sprintf("/admin/questionnaires/%d/file/%d", b.id, file), nil); w.Code != http.StatusNotFound {
		t.Errorf("file under another questionnaire: %d", w.Code)
	}
	for _, p := range []string{"/admin/questionnaires", fmt.Sprintf("/admin/questionnaires/%d", a.id), fmt.Sprintf("/admin/questionnaires/%d/file/%d", a.id, file)} {
		if w := prospectDo(a.mux, a.owner.User.Email, "GET", p, nil); w.Code != http.StatusNotFound {
			t.Errorf("not staff, %s: %d", p, w.Code)
		}
		if w := prospectDo(a.mux, prospectAdmin, "GET", p, nil); w.Code != http.StatusOK {
			t.Errorf("staff, %s: %d", p, w.Code)
		}
	}

	// Staff prepare; they can't touch what the owner answered.
	admin := func(path string, f url.Values) int {
		return prospectDo(a.mux, prospectAdmin, "POST", fmt.Sprintf("/admin/questionnaires/%d%s", a.id, path), f).Code
	}
	if c := admin("/prepare", url.Values{"question": {"phone"}, "answer": {"(318) 555-0100"}, "note": {"From your sign"}}); c != http.StatusSeeOther {
		t.Fatalf("prepare: %d", c)
	}
	if s, v := a.answer("phone"); s != "open" || v != "" {
		t.Errorf("preparing answered the question: %s %q", s, v)
	}
	a.save("phone", "confirm", "shown", "(318) 555-0100")
	if c := admin("/prepare", url.Values{"question": {"phone"}, "answer": {"318 555 0199"}}); c != http.StatusConflict {
		t.Errorf("staff changed an answered question: %d", c)
	}

	// One questionnaire per business; a new link ends the old; stop ends it.
	if w := prospectDo(a.mux, prospectAdmin, "POST", "/admin/questionnaires", url.Values{"business": {fmt.Sprint(a.ws)}, "template": {"gas-kitchen"}}); w.Code != http.StatusConflict {
		t.Errorf("a second questionnaire: %d", w.Code)
	}
	w = prospectDo(a.mux, prospectAdmin, "POST", fmt.Sprintf("/admin/questionnaires/%d/link", a.id), nil)
	next := askLinkRE.FindStringSubmatch(w.Body.String())
	if next == nil || a.as(a.key, "GET", "/answers", nil).Code != http.StatusNotFound || a.as(next[1], "GET", "/answers", nil).Code != http.StatusOK {
		t.Fatal("a new link must replace the old one")
	}
	if s, _ := a.answer("phone"); s != "confirmed" {
		t.Error("a new link lost an answer")
	}
	admin("/stop", nil)
	if c := a.as(next[1], "GET", "/answers", nil).Code; c != http.StatusNotFound {
		t.Errorf("stopped link: %d", c)
	}
	if _, err := b.pool.Exec(b.ctx, `UPDATE owner_questionnaires SET expires_at=now()-interval '1 second' WHERE id=$1`, b.id); err != nil {
		t.Fatal(err)
	}
	if c := b.save("name", "unsure"); c != http.StatusNotFound {
		t.Errorf("expired link: %d", c)
	}
	var leaked int
	if err := a.pool.QueryRow(a.ctx, `SELECT count(*) FROM owner_questionnaires q WHERE to_jsonb(q)::text LIKE '%'||$1||'%'`, a.key).Scan(&leaked); err != nil || leaked != 0 {
		t.Errorf("the key itself is stored: %d %v", leaked, err)
	}
}

// Details of a store that isn't live are private from staff, so the
// questionnaire starts without them.
func TestQuestionnairePrivateStoreIsNotPrefilled(t *testing.T) {
	e := newDelegEnv(t)
	if _, err := e.pool.Exec(e.ctx, `UPDATE storefronts SET enabled=FALSE, pickup_address='Secret Rd', public_phone='318 555 0100' WHERE workspace_id=$1`, e.ws); err != nil {
		t.Fatal(err)
	}
	id, _, err := repository.CreateQuestionnaire(e.ctx, e.pool, prospectAdmin, e.ws, "gas-kitchen", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	q, err := repository.QuestionnaireByID(e.ctx, e.pool, id)
	if err != nil || q.Answers["address"].Known != "" || q.Answers["phone"].Known != "" {
		t.Fatalf("prefilled from a private store: %+v, %v", q.Answers, err)
	}
}

func TestQuestionnaireHoursText(t *testing.T) {
	for in, want := range map[string]string{
		"1=300-1200": "Monday: 5:00 AM to 8:00 PM\nTuesday: closed",
		"0=0-1440;1=0-1440;2=0-1440;3=0-1440;4=0-1440;5=0-1440;6=0-1440": "Every day, all day",
	} {
		h, err := domain.DecodeHours(in)
		if got := domain.HoursText(h); err != nil || !strings.HasPrefix(got, want) {
			t.Errorf("%s = %q, %v", in, got, err)
		}
	}
	for _, bad := range []string{"9=1-2", "1=5", "x", "1=-5-10", "1=0-99999"} {
		if _, err := domain.DecodeHours(bad); err == nil {
			t.Errorf("read %q", bad)
		}
	}
}

func TestPrepareQuestionnaireFileRefusesHugePictures(t *testing.T) {
	var b bytes.Buffer
	if err := jpeg.Encode(&b, image.NewGray(image.Rect(0, 0, 9000, 6000)), nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := services.PrepareQuestionnaireFile(b.Bytes(), false); err == nil {
		t.Error("decoded a 54-megapixel picture")
	}
}
