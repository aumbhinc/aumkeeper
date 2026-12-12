package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestBusinessPlanMetrics(t *testing.T) {
	count := 0
	h := NewBusinessPlanHandler(featureRenderer(t), func(context.Context) { count++ })
	for _, tc := range []struct {
		method, body string
		want         int
	}{
		{http.MethodGet, "", 0},
		{http.MethodPost, "idea=shop", 0},
		{http.MethodPost, "idea=shop&capital=2000&startup=1000&revenue=2000&fixed=500&margin=50", 1},
	} {
		r := httptest.NewRequest(tc.method, "/tools/business-plan-generator", strings.NewReader(tc.body))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		h.ServeHTTP(httptest.NewRecorder(), r)
		if count != tc.want {
			t.Fatalf("count = %d, want %d", count, tc.want)
		}
	}
}
