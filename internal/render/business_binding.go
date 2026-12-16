package render

import (
	"bytes"
	"html"
	"regexp"
)

// Business binding (#841). Every signed-in page names the business it was
// rendered for: each POST form gets a hidden BusinessField, and the page's
// fetch and XHR writes send BusinessHeader (static/js/business-binding.js).
// RequireWorkspace compares it with the session's business and refuses a
// mismatch, so a form left open across a change of business saves nothing.
const (
	BusinessField  = "_business"
	BusinessHeader = "X-AumKeeper-Business"
)

var (
	formTag     = regexp.MustCompile(`(?is)<form\b[^>]*>`)
	postMethod  = regexp.MustCompile(`(?i)\bmethod\s*=\s*["']?post\b`)
	scriptBlock = regexp.MustCompile(`(?is)<script\b.*?</script\s*>`)
)

// BindForms adds a hidden BusinessField with business right after the
// opening tag of every POST form in page. Script blocks are left alone, so
// form markup built in JavaScript strings is not changed. An empty business
// returns page unchanged.
func BindForms(page []byte, business string) []byte {
	if business == "" {
		return page
	}
	field := []byte(`<input type="hidden" name="` + BusinessField + `" value="` + html.EscapeString(business) + `">`)
	bind := func(segment []byte) []byte {
		return formTag.ReplaceAllFunc(segment, func(tag []byte) []byte {
			if !postMethod.Match(tag) {
				return tag
			}
			return append(append(make([]byte, 0, len(tag)+len(field)), tag...), field...)
		})
	}
	var out bytes.Buffer
	out.Grow(len(page) + 256)
	last := 0
	for _, s := range scriptBlock.FindAllIndex(page, -1) {
		out.Write(bind(page[last:s[0]]))
		out.Write(page[s[0]:s[1]])
		last = s[1]
	}
	out.Write(bind(page[last:]))
	return out.Bytes()
}
