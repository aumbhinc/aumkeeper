package main

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
)

// On New sale, an amount typed with the business's own symbol is read as
// that amount. "Rs. 250" once lost its symbol but kept the dot, and became
// Rs 0.25. Another currency's symbol is refused, not relabelled.
func TestTypedRupeesOnNewSaleInBrowser(t *testing.T) {
	_, chrome := needBrowser(t)
	ctx := context.Background()
	b, owner, pool := currencyOwner(t, ctx, "e2e_typed_rupees", "NP", "NPR")
	seedMoney(t, ctx, b, owner.Workspace.ID, pool)
	t.Chdir("../..")
	srv := httptest.NewServer(b.app)
	defer srv.Close()

	allocCtx, cancelAlloc := chromeAllocator(ctx, chrome)
	defer cancelAlloc()
	bctx, cancel := newChrome(t, allocCtx)
	defer cancel()
	bctx, cancelT := context.WithTimeout(bctx, 60*time.Second)
	defer cancelT()
	if err := chromedp.Run(bctx,
		network.SetCookie("aumkeeper_session", b.cookies["aumkeeper_session"]).WithDomain("127.0.0.1").WithPath("/").WithHTTPOnly(true),
		chromedp.Navigate(srv.URL+"/addorder"),
		chromedp.WaitVisible(`.tile[data-name="Ilam tea"]`, chromedp.ByQuery),
		chromedp.Click(`.tile[data-name="Ilam tea"]`, chromedp.ByQuery),
	); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ typed, want string }{
		{"Rs. 250", "Rs 250.00"}, {"Rs.250", "Rs 250.00"}, {"rs 1,000.50", "Rs 1,000.50"}, {"Rs .50", "Rs 0.50"}, {"75", "Rs 75.00"},
		{"$250", "refused"},
	} {
		var got string
		if err := chromedp.Run(bctx, chromedp.Evaluate(`(typed => {
			const $ = id => document.getElementById(id);
			$("orderDiscRemove").click();
			$("editOrderDisc").click();
			$("orderDiscInput").value = typed;
			$("orderDiscApply").click();
			return $("orderDiscErr").hidden ? $("sOrderDisc").textContent.replace(/^[−-]/, "") : "refused";
		})("`+c.typed+`")`, &got)); err != nil {
			t.Fatal(err)
		}
		if got != c.want {
			t.Errorf("discount typed %q: %q, want %q", c.typed, got, c.want)
		}
	}
}
