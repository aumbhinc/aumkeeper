package render

import (
	"bytes"
	"html"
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

// BindForms adds a hidden BusinessField with business right after the
// opening tag of every POST form in page. Script blocks are left alone, so
// form markup built in JavaScript strings is not changed. An empty business
// returns page unchanged.
//
// The busiest pages run to 20 MB with thousands of forms, and the regexp
// passes this replaced cost more than the page speed budget allows, so it
// is one forward scan over '<' bytes: a <script> element is copied as
// is up to its closing tag, and a <form> opening tag (up to its first '>')
// gets the field when its method is POST.
func BindForms(page []byte, business string) []byte {
	if business == "" {
		return page
	}
	field := []byte(`<input type="hidden" name="` + BusinessField + `" value="` + html.EscapeString(business) + `">`)
	var out bytes.Buffer
	out.Grow(len(page) + len(page)/64)
	last, i := 0, 0
	for {
		j := bytes.IndexByte(page[i:], '<')
		if j < 0 {
			break
		}
		i += j
		switch {
		case hasTagName(page[i+1:], "script"):
			end := scriptEnd(page[i:])
			if end < 0 {
				// Unclosed script: the rest of the page is script text.
				out.Write(page[last:])
				return out.Bytes()
			}
			i += end + len("</script")
		case hasTagName(page[i+1:], "form"):
			close := bytes.IndexByte(page[i:], '>')
			if close < 0 {
				out.Write(page[last:])
				return out.Bytes()
			}
			tagEnd := i + close + 1
			if isPostForm(page[i:tagEnd]) {
				out.Write(page[last:tagEnd])
				out.Write(field)
				last = tagEnd
			}
			i = tagEnd
		default:
			i++
		}
	}
	out.Write(page[last:])
	return out.Bytes()
}

// hasTagName reports whether b starts with name (any case) followed by a
// byte that ends a tag name, so "form" matches "<form " and "<FORM>" but
// not "<formula>".
func hasTagName(b []byte, name string) bool {
	if len(b) <= len(name) {
		return false
	}
	for k := 0; k < len(name); k++ {
		if lower(b[k]) != name[k] {
			return false
		}
	}
	switch b[len(name)] {
	case ' ', '\t', '\n', '\r', '\f', '>', '/':
		return true
	}
	return false
}

// scriptEnd is the index of the "</script" that closes a script element
// starting at b[0]: one followed by whitespace, '/' or '>', so text such as
// "</scripts>" inside the script does not end it. -1 if none.
func scriptEnd(b []byte) int {
	for i := 0; ; {
		j := indexFold(b[i:], "</script")
		if j < 0 {
			return -1
		}
		i += j
		if hasTagName(b[i+2:], "script") {
			return i
		}
		i++
	}
}

// indexFold is the index of the first case-insensitive match of the
// lower-case ASCII needle in b, or -1. A needle that starts with a letter
// scans for both cases on every pass, so use it on short input (one tag);
// on a whole page, start the needle with a non-letter such as '<'.
func indexFold(b []byte, needle string) int {
	first, upper := needle[0], needle[0]
	if 'a' <= first && first <= 'z' {
		upper = first - ('a' - 'A')
	}
	for i := 0; i+len(needle) <= len(b); {
		j := bytes.IndexByte(b[i:], first)
		if upper != first {
			if k := bytes.IndexByte(b[i:], upper); k >= 0 && (j < 0 || k < j) {
				j = k
			}
		}
		if j < 0 {
			return -1
		}
		i += j
		if len(b)-i < len(needle) {
			return -1
		}
		match := true
		for k := 1; k < len(needle); k++ {
			if lower(b[i+k]) != needle[k] {
				match = false
				break
			}
		}
		if match {
			return i
		}
		i++
	}
	return -1
}

func lower(c byte) byte {
	if 'A' <= c && c <= 'Z' {
		return c + 'a' - 'A'
	}
	return c
}

// isPostForm reports whether an opening form tag has method=post, in any
// case, with or without quotes or spaces around '=' (the same tags as the
// pattern \bmethod\s*=\s*["']?post\b).
func isPostForm(tag []byte) bool {
	for i := 0; ; {
		j := indexFold(tag[i:], "method")
		if j < 0 {
			return false
		}
		at := i + j
		i = at + len("method")
		if at > 0 && isWord(tag[at-1]) {
			continue
		}
		k := skipSpace(tag, i)
		if k >= len(tag) || tag[k] != '=' {
			continue
		}
		k = skipSpace(tag, k+1)
		if k < len(tag) && (tag[k] == '"' || tag[k] == '\'') {
			k++
		}
		if len(tag)-k >= 4 && lower(tag[k]) == 'p' && lower(tag[k+1]) == 'o' && lower(tag[k+2]) == 's' && lower(tag[k+3]) == 't' &&
			(len(tag)-k == 4 || !isWord(tag[k+4])) {
			return true
		}
	}
}

func skipSpace(b []byte, i int) int {
	for i < len(b) {
		switch b[i] {
		case ' ', '\t', '\n', '\r', '\f':
			i++
		default:
			return i
		}
	}
	return i
}

func isWord(c byte) bool {
	return c == '_' || '0' <= c && c <= '9' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
}
