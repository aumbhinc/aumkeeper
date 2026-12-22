package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"aumkeeper/internal/render"
)

// main serves a first set of routes without a database and builds a second
// set when the database is ready. A store-not-found page answered meanwhile
// must not race with that (review of #1208). Run with -race.
func TestStoreNotFoundWhileRoutesAreRebuilt(t *testing.T) {
	t.Setenv("BASE_URL", "https://aumkeeper.com")
	renderer := render.NewRenderer(loadTemplates(t), false)
	first := buildRoutes(renderer, nil)

	stop, done := make(chan struct{}), make(chan struct{})
	started := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; ; i++ {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "https://aumkeeper.com/shop/example-bakery/no/such/page", nil)
			first.ServeHTTP(rec, req)
			if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), `href="https://aumkeeper.com/online-store"`) {
				t.Errorf("status %d, body %.200s", rec.Code, rec.Body.String())
				if i == 0 {
					close(started)
				}
				return
			}
			if i == 0 {
				close(started)
			}
			select {
			case <-stop:
				return
			default:
			}
		}
	}()
	<-started
	for range 3 {
		buildRoutes(renderer, nil)
	}
	close(stop)
	<-done
}
