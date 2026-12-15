package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/render"

	"github.com/chromedp/chromedp"
)

// TestPublicPagesAudit is the repeatable part of issue 700: every public
// marketing page, found from the sitemap, is opened in a real browser on a
// phone and a computer and checked for what a machine can judge. It checks
// accessibility (the #412 audit), reflow at 320px, no sideways scroll at
// 1440px, a title, a description and a canonical address, a way to sign
// up, and that every link to another AumKeeper page works. Screenshots for
// the visual review come from TestScreenshots.
func TestPublicPagesAudit(t *testing.T) {
	chrome := chromePath()
	if chrome == "" {
		t.Skip("needs Chrome")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	t.Setenv("BASE_URL", base)
	templates := loadTemplates(t)
	t.Chdir("../..")
	srv := httptest.NewUnstartedServer(secureHandler(buildRoutes(render.NewRenderer(templates, false), nil), true))
	srv.Listener.Close()
	srv.Listener = ln
	srv.Start()
	defer srv.Close()

	client := &http.Client{Timeout: 10 * time.Second}
	status := func(path string) int {
		resp, err := client.Get(base + path)
		if err != nil {
			return 0
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return resp.StatusCode
	}
	resp, err := client.Get(base + "/sitemap.xml")
	if err != nil {
		t.Fatal(err)
	}
	sitemap, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	var pages []string
	for _, m := range regexp.MustCompile(`<loc>https://aumkeeper\.com(/[^<]*)</loc>`).FindAllStringSubmatch(string(sitemap), -1) {
		pages = append(pages, m[1])
	}
	if len(pages) < 10 {
		t.Fatalf("sitemap lists %d pages; expected the public site", len(pages))
	}
	// The help page is linked from every footer but may not be in the
	// sitemap; audit it too.
	if !strings.Contains(string(sitemap), "aumkeeper.com/help<") {
		pages = append(pages, "/help")
	}

	opts := append(chromedp.DefaultExecAllocatorOptions[:], chromedp.ExecPath(chrome))
	allocCtx, cancelAlloc := chromedp.NewExecAllocator(context.Background(), opts...)
	defer cancelAlloc()

	const pageFacts = `(() => {
	  const meta = n => { const m = document.querySelector('meta[name="' + n + '"]'); return m ? m.content.trim() : ""; };
	  const canon = document.querySelector('link[rel="canonical"]');
	  return {
	    title: document.title.trim(),
	    description: meta("description"),
	    canonical: canon ? canon.getAttribute("href") : "",
	    signup: !!document.querySelector('form[action="/auth/start"], a[href$="#start"]'),
	    links: [...new Set([...document.querySelectorAll('a[href^="/"]')].map(a => a.getAttribute("href").split("#")[0]).filter(h => h && !h.startsWith("//")))],
	    wide: document.documentElement.scrollWidth > document.documentElement.clientWidth + 1 ? document.documentElement.scrollWidth : 0,
	  };
	})()`
	type facts struct {
		Title       string   `json:"title"`
		Description string   `json:"description"`
		Canonical   string   `json:"canonical"`
		Signup      bool     `json:"signup"`
		Links       []string `json:"links"`
		Wide        int      `json:"wide"`
	}
	allLinks := map[string][]string{}
	for _, path := range pages {
		t.Run(path, func(t *testing.T) {
			bctx, cancel := chromedp.NewContext(allocCtx)
			defer cancel()
			bctx, cancelT := context.WithTimeout(bctx, 45*time.Second)
			defer cancelT()
			var phone, desktop facts
			var faults []string
			var reflow string
			if err := chromedp.Run(bctx,
				chromedp.EmulateViewport(390, 844, chromedp.EmulateMobile),
				chromedp.Navigate(base+path),
				chromedp.WaitReady("body", chromedp.ByQuery),
				chromedp.Sleep(200*time.Millisecond),
				chromedp.Evaluate(a11yAudit, &faults),
				chromedp.Evaluate(pageFacts, &phone),
				chromedp.EmulateViewport(320, 640, chromedp.EmulateMobile),
				chromedp.Sleep(150*time.Millisecond),
				chromedp.Evaluate(a11yReflow, &reflow),
				chromedp.EmulateViewport(1440, 900),
				chromedp.Sleep(150*time.Millisecond),
				chromedp.Evaluate(pageFacts, &desktop),
			); err != nil {
				t.Fatal(err)
			}
			if reflow != "" {
				faults = append(faults, "reflow at 320px: "+reflow)
			}
			if desktop.Wide > 0 {
				faults = append(faults, "sideways scroll at 1440px: page is "+itoa(desktop.Wide)+"px wide")
			}
			if phone.Title == "" {
				faults = append(faults, "no <title>")
			}
			if n := len(phone.Description); n < 50 || n > 170 {
				faults = append(faults, "meta description is "+itoa(n)+" characters; search results show about 50 to 160")
			}
			if want := "https://aumkeeper.com" + path; phone.Canonical != want {
				faults = append(faults, "canonical is "+strconvQuote(phone.Canonical)+", want "+want)
			}
			if !phone.Signup {
				faults = append(faults, "no way to sign up or reach the signup form")
			}
			for _, l := range phone.Links {
				allLinks[l] = append(allLinks[l], path)
			}
			if len(faults) > 0 {
				t.Errorf("%s: %d faults:\n  %s", path, len(faults), strings.Join(faults, "\n  "))
			}
		})
	}

	// Every link to another AumKeeper page answers (a redirect is fine).
	// The server here has no database, so signed-in pages such as /billing
	// answer 503 from dbUnavailable: the route exists, which is what this
	// checks. A missing page answers 404 and still fails.
	links := make([]string, 0, len(allLinks))
	for l := range allLinks {
		links = append(links, l)
	}
	sort.Strings(links)
	for _, l := range links {
		u, err := url.Parse(l)
		if err != nil {
			t.Errorf("bad link %q on %v", l, allLinks[l])
			continue
		}
		if code := status(u.RequestURI()); code == 0 || (code >= 400 && code != http.StatusServiceUnavailable) {
			t.Errorf("link %s answers %d (linked from %v)", l, code, allLinks[l])
		}
	}
}

func strconvQuote(s string) string { return `"` + s + `"` }
