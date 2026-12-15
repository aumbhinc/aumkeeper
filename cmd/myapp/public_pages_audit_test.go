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
	pages := publicPageRoutes(t, base)

	allocCtx, cancelAlloc := chromeAllocator(context.Background(), chrome)
	defer cancelAlloc()

	const pageFacts = `(() => {
	  const meta = n => { const m = document.querySelector('meta[name="' + n + '"]'); return m ? m.content.trim() : ""; };
	  const prop = n => { const m = document.querySelector('meta[property="' + n + '"], meta[name="' + n + '"]'); return m ? m.content.trim() : ""; };
	  const canon = document.querySelector('link[rel="canonical"]');
	  return {
	    ogTitle: prop("og:title"),
	    ogDescription: prop("og:description"),
	    ogURL: prop("og:url"),
	    ogType: prop("og:type"),
	    ogImage: prop("og:image"),
	    twitterCard: prop("twitter:card"),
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

		OGTitle       string `json:"ogTitle"`
		OGDescription string `json:"ogDescription"`
		OGURL         string `json:"ogURL"`
		OGType        string `json:"ogType"`
		OGImage       string `json:"ogImage"`
		TwitterCard   string `json:"twitterCard"`
	}
	type weight struct {
		Scripts int      `json:"scripts"`
		Styles  int      `json:"styles"`
		Outside []string `json:"outside"`
	}
	allLinks := map[string][]string{}
	for _, path := range pages {
		t.Run(path, func(t *testing.T) {
			bctx, cancel := newChrome(t, allocCtx)
			defer cancel()
			bctx, cancelT := context.WithTimeout(bctx, 45*time.Second)
			defer cancelT()
			var phone, desktop facts
			var faults []string
			var reflow string
			var load weight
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
				chromedp.Evaluate(pageWeight, &load),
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

			// Social previews: what a chat app or social network shows when
			// the address is shared (#700).
			for _, c := range []struct{ name, got string }{
				{"og:title", phone.OGTitle}, {"og:description", phone.OGDescription},
				{"og:type", phone.OGType}, {"twitter:card", phone.TwitterCard},
			} {
				if c.got == "" {
					faults = append(faults, "no "+c.name+" tag")
				}
			}
			if want := "https://aumkeeper.com" + path; phone.OGURL != want {
				faults = append(faults, "og:url is "+strconvQuote(phone.OGURL)+", want the canonical "+want)
			}
			switch {
			case phone.OGImage == "" && path == "/":
				// The home page's head lives in home.html, which draft PR
				// 665 is rewriting; it has no og:image today. Remove this
				// case once #665 lands so the home page is held to the
				// same rule as every other page.
			case phone.OGImage == "":
				faults = append(faults, "no og:image tag")
			default:
				if fault := checkOGImage(client, base, phone.OGImage); fault != "" {
					faults = append(faults, fault)
				}
			}

			// Loading weight, by counting rather than timing: document
			// size, the scripts and stylesheets the page links, and any
			// request to another host.
			body := fetchBody(client, base+path)
			t.Logf("%s: html %d bytes, %d scripts, %d stylesheets, other hosts %v", path, len(body), load.Scripts, load.Styles, load.Outside)
			if len(body) > htmlBudgetBytes {
				faults = append(faults, "HTML is "+itoa(len(body))+" bytes; budget is "+itoa(htmlBudgetBytes))
			}
			if load.Scripts > scriptBudget {
				faults = append(faults, itoa(load.Scripts)+" scripts load; budget is "+itoa(scriptBudget))
			}
			if load.Styles > stylesheetBudget {
				faults = append(faults, itoa(load.Styles)+" stylesheets load; budget is "+itoa(stylesheetBudget))
			}
			for _, h := range load.Outside {
				if !allowedThirdPartyHosts[h] {
					faults = append(faults, "loads from another host: "+h)
				}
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

// Loading-weight budgets. Measured on main (bb78566), the largest public
// page (the business plan generator) is about 55 KB of HTML and no page
// links more than 2 stylesheets or 2 scripts; each budget leaves about 30%
// headroom. The per-page numbers are logged by every run (go test -v), so
// tighten these when a CI run shows the real figures.
const (
	htmlBudgetBytes  = 70000
	scriptBudget     = 3
	stylesheetBudget = 3
)

// allowedThirdPartyHosts lists hosts a public page may load from. None is
// loaded today. The Google Ads tag (www.googletagmanager.com, from
// internal/adtag) is added to the home and audience pages only when
// GOOGLE_ADS_TAG_ID is set, which it is not in this test.
var allowedThirdPartyHosts = map[string]bool{}

// pageWeight counts the distinct scripts and stylesheets a page links and
// lists every host other than the page's own that it requested.
const pageWeight = `(() => {
  const uniq = a => [...new Set(a)];
  const scripts = uniq([...document.querySelectorAll("script[src]")].map(s => s.src));
  const styles = uniq([...document.querySelectorAll('link[rel~="stylesheet"]')].map(l => l.href));
  const seen = performance.getEntriesByType("resource").map(e => e.name)
    .concat(scripts, styles, [...document.querySelectorAll("img[src], iframe[src], source[src]")].map(e => e.src));
  const hosts = seen.map(u => { try { return new URL(u, location.href); } catch (e) { return null; } })
    .filter(u => u && /^https?:$/.test(u.protocol) && u.origin !== location.origin).map(u => u.host);
  return { scripts: scripts.length, styles: styles.length, outside: uniq(hosts) };
})()`

// publicPageRoutes lists every public marketing route: the sitemap's pages
// plus /help, which every footer links but the sitemap may omit. The audit
// and the screenshot test both use it, so they cover the same pages.
func publicPageRoutes(t *testing.T, base string) []string {
	t.Helper()
	client := &http.Client{Timeout: 10 * time.Second}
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
	if !strings.Contains(string(sitemap), "aumkeeper.com/help<") {
		pages = append(pages, "/help")
	}
	return pages
}

// fetchBody returns the response body of a GET, or nil when it fails.
func fetchBody(client *http.Client, u string) []byte {
	resp, err := client.Get(u)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return b
}

// checkOGImage returns a fault when the og:image address is not an absolute
// https address on the production host that this app serves as an image.
// The app is asked for the same path on the test server.
func checkOGImage(client *http.Client, base, image string) string {
	u, err := url.Parse(image)
	if err != nil || u.Scheme != "https" || u.Host != "aumkeeper.com" || !strings.HasPrefix(u.Path, "/") {
		return "og:image " + strconvQuote(image) + " is not an absolute https://aumkeeper.com address"
	}
	resp, err := client.Get(base + u.RequestURI())
	if err != nil {
		return "og:image " + strconvQuote(image) + " could not be fetched: " + err.Error()
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "image/") {
		return "og:image " + strconvQuote(image) + " answers " + itoa(resp.StatusCode) + " " + resp.Header.Get("Content-Type") + " from the app; want 200 and an image"
	}
	return ""
}

func strconvQuote(s string) string { return `"` + s + `"` }
