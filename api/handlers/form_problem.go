package handlers

import (
	"net/http"
	"net/url"
	"strings"

	"aumkeeper/internal/render"
)

// formProblem answers a form the server refused before saving anything
// (#1347). A person gets a page saying what happened, with a link back to
// the page they came from. The link is an ordinary visit: reloading the
// answer to a form makes the browser offer to send it again. A script gets
// the text alone.
func formProblem(w http.ResponseWriter, r *http.Request, status int, title, text string) {
	if !acceptsHTML(r) {
		http.Error(w, text, status)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	renderShopMessage(w, status, title, text, formPage(r), "Open the page again")
}

// acceptsHTML reports whether a person's browser is asking, not a script.
func acceptsHTML(r *http.Request) bool {
	return r.Header.Get(render.BusinessHeader) == "" && strings.Contains(r.Header.Get("Accept"), "text/html")
}

// formPage is the path of the page that sent the form, from Referer, or the
// dashboard when that is missing or is not a page of this site.
func formPage(r *http.Request) string {
	const fallback = "/dashboard"
	u, err := url.Parse(r.Header.Get("Referer"))
	if err != nil || !strings.EqualFold(u.Host, r.Host) || (u.Scheme != "https" && u.Scheme != "http") {
		return fallback
	}
	p := u.EscapedPath()
	// "//host" and "/\host" would leave the site.
	if !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") || strings.Contains(p, `\`) {
		return fallback
	}
	if u.RawQuery != "" {
		p += "?" + u.RawQuery
	}
	return p
}
