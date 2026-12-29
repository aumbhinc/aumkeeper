package main

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"

	"github.com/chromedp/chromedp"
)

// On a slow connection, one press of Send right after typing sends the
// answers, the last one included (#1570).
func TestQuestionnaireSendOnSlowPhone(t *testing.T) {
	dbURL, chrome := needBrowser(t)
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_questionnaire_send")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	ws := newAccount(t, ctx, pool, "slow-owner@example.test").Workspace.ID
	id, key, err := repository.CreateQuestionnaire(ctx, pool, "staff@example.test", ws, "gas-kitchen", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	t.Setenv("BASE_URL", base)
	templates := loadTemplates(t)
	t.Chdir("../..")
	app := secureHandler(buildRoutes(render.NewRenderer(templates, false), pool), true)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/answers/save" {
			time.Sleep(400 * time.Millisecond)
		}
		app.ServeHTTP(w, r)
	}))
	srv.Listener.Close()
	srv.Listener = ln
	srv.Start()
	defer srv.Close()

	allocCtx, cancelAlloc := chromeAllocator(ctx, chrome)
	defer cancelAlloc()
	bctx, cancel := newChrome(t, allocCtx)
	defer cancel()
	bctx, cancelT := context.WithTimeout(bctx, time.Minute)
	defer cancelT()
	if err := chromedp.Run(bctx, chromedp.EmulateViewport(390, 844, chromedp.EmulateMobile), chromedp.Navigate(base+"/answers?k="+key),
		chromedp.WaitVisible(`#ask-send [name=name]`, chromedp.ByQuery), chromedp.SendKeys(`#ask-send [name=name]`, "Sam", chromedp.ByQuery),
		chromedp.Click(`#ask-send [name=consent]`, chromedp.ByQuery),
		chromedp.SendKeys(`#q-products textarea`, "Cold drinks", chromedp.ByQuery),
		chromedp.Click(`#ask-send button`, chromedp.ByQuery)); err != nil {
		t.Fatalf("send: %v", err)
	}
	// The page leaves by itself, so wait for the answers rather than for it.
	var q repository.Questionnaire
	for range 100 {
		if q, err = repository.QuestionnaireByID(ctx, pool, id); err != nil || q.Submitted != nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil || q.Submitted == nil || q.Answers["products"].Answer != "Cold drinks" {
		t.Errorf("sent %v, products %q, %v", q.Submitted, q.Answers["products"].Answer, err)
	}
}
