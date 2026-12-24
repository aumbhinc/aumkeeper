// Package menufetch downloads the one public web page, PDF or picture that
// an owner names as their menu (#1103). The address is typed by a person, so
// it is treated as hostile: only public addresses on the web's own ports are
// reached, checked at the moment of connecting so that a name can't be
// pointed at our own network, and size and time are capped.
package menufetch

import (
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// MaxBytes is the largest page or file read.
	MaxBytes = 10 << 20
	timeout  = 15 * time.Second
	maxHops  = 5
	agent    = "AumKeeper-MenuImport/1.0 (+https://aumkeeper.com)"
)

// Error is a problem the owner can act on, as a sentence.
type Error struct{ Message string }

func (e *Error) Error() string { return e.Message }

var errPrivate = errors.New("menufetch: not a public address")

// Fetcher downloads pages. The zero value reaches public addresses only.
type Fetcher struct {
	// allow replaces the check on where a connection goes, in tests.
	allow func(netip.AddrPort) bool
}

// Address checks a typed address. "example.com/menu" means https.
func Address(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw != "" && !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || len(raw) > 2000 || u.Hostname() == "" || u.User != nil || u.Scheme != "https" && u.Scheme != "http" {
		return nil, &Error{"Enter the web address of the menu, such as https://example.com/menu."}
	}
	return u, nil
}

// Get downloads raw. Errors the owner can act on are *Error.
func (f Fetcher) Get(ctx context.Context, raw string) ([]byte, error) {
	u, err := Address(raw)
	if err != nil {
		return nil, err
	}
	allow := f.allow
	if allow == nil {
		allow = public
	}
	dialer := &net.Dialer{Timeout: 5 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
		// address is the resolved IP that is about to be connected to.
		to, err := netip.ParseAddrPort(address)
		if err != nil || !allow(to) {
			return errPrivate
		}
		return nil
	}}
	client := &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			Proxy: nil, DialContext: dialer.DialContext, DisableKeepAlives: true,
			TLSHandshakeTimeout: 5 * time.Second, ResponseHeaderTimeout: 10 * time.Second, MaxResponseHeaderBytes: 64 << 10,
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxHops {
				return errors.New("too many redirects")
			}
			// The address can hold something private, and the next site has
			// no need of it.
			req.Header.Del("Referer")
			_, err := Address(req.URL.String())
			return err
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, &Error{"Enter the web address of the menu, such as https://example.com/menu."}
	}
	req.Header.Set("User-Agent", agent)
	req.Header.Set("Accept", "text/html,application/pdf,image/*;q=0.8")
	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, errPrivate) {
			return nil, &Error{"That address isn't a public web page. Check it, or upload the menu as a PDF or photo."}
		}
		return nil, &Error{"We couldn't open that web page. Check the address, or upload the menu as a PDF or photo."}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, &Error{fmt.Sprintf("That website didn't let us open the page (code %d). Upload the menu as a PDF or photo instead.", resp.StatusCode)}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxBytes+1))
	if err != nil {
		return nil, &Error{"The web page stopped partway. Try again, or upload the menu as a PDF or photo."}
	}
	if len(data) > MaxBytes {
		return nil, &Error{"That page is larger than 10 MB. Upload the menu as a PDF or photo instead."}
	}
	return data, nil
}

// notPublic are ranges that IsGlobalUnicast and IsPrivate let through:
// shared, test and translation addresses, some of which lead back inside.
var notPublic = func() (out []netip.Prefix) {
	for _, s := range []string{"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "198.18.0.0/15", "198.51.100.0/24",
		"203.0.113.0/24", "240.0.0.0/4", "64:ff9b::/96", "64:ff9b:1::/48", "100::/64", "2001::/23", "2001:db8::/32", "2002::/16",
		"192.88.99.0/24", "::/96", "::ffff:0:0:0/96", "fec0::/10", "3fff::/20", "5f00::/16"} {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}()

func public(to netip.AddrPort) bool {
	ip := to.Addr().Unmap()
	if to.Port() != 443 && to.Port() != 80 || !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Zone() != "" {
		return false
	}
	for _, p := range notPublic {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

// rawTags hold no menu text: their content is skipped whole.
var rawTags = []string{"script", "style", "svg", "noscript", "template", "title"}

// struckTags hold what no longer counts, such as the price before a sale.
var struckTags = map[string]bool{"s": true, "del": true, "strike": true}

// spacedTags stay on the line but part words; joinedTags are styling inside
// a word ("<b>T</b>ea").
var (
	spacedTags = map[string]bool{"a": true, "span": true, "small": true, "sup": true, "sub": true, "mark": true, "abbr": true}
	joinedTags = map[string]bool{"b": true, "i": true, "em": true, "strong": true, "u": true, "font": true, "wbr": true}
)

// maxStructured is how much search-engine data of a page is kept.
const maxStructured = 100_000

// pageText collects a page's text with single spaces and no blank lines, and
// stops taking any once it is full, so a page of one-letter lines costs no
// more memory than the text that is kept (review of #1404).
type pageText struct {
	strings.Builder
	limit int
	gap   byte // the space or line break owed before the next word
}

func (t *pageText) full() bool { return t.Len() >= t.limit }

func (t *pageText) space() {
	if t.gap == 0 {
		t.gap = ' '
	}
}

func (t *pageText) line() { t.gap = '\n' }

func (t *pageText) add(s string) {
	for _, r := range s {
		if t.full() {
			return
		}
		switch {
		case r == '\n' || r == '\r':
			t.line()
		case unicode.IsSpace(r):
			t.space()
		default:
			if t.gap != 0 && t.Len() > 0 {
				t.WriteByte(t.gap)
			}
			t.gap = 0
			t.WriteRune(r)
		}
	}
}

// addHTML adds text with its character references read, a piece at a time.
func (t *pageText) addHTML(s string) {
	for len(s) > 0 && !t.full() {
		n := min(len(s), 32<<10)
		if n < len(s) { // not inside "&amp;" or a letter
			if cut := strings.LastIndexAny(s[:n], " \n>"); cut > 0 {
				n = cut + 1
			} else {
				for n < len(s) && !utf8.RuneStart(s[n]) {
					n++
				}
			}
		}
		t.add(html.UnescapeString(s[:n]))
		s = s[n:]
	}
}

// Text is what a web page says, one line per block, up to limit bytes, with
// any structured menu data the page carries for search engines after it. It
// reads the page once, however the page is written: every step moves
// forward, and a closing tag that isn't there is looked for only once.
func Text(page []byte, limit int) string {
	src := strings.ToValidUTF8(string(page), " ")
	low := asciiLower(src)
	text, extra := &pageText{limit: limit}, &pageText{limit: maxStructured}
	missing := map[string]bool{} // closing tags known not to follow
	for i := 0; i < len(src) && !(text.full() && extra.full()); {
		open := strings.IndexByte(src[i:], '<')
		if open < 0 {
			text.addHTML(src[i:])
			break
		}
		text.addHTML(src[i : i+open])
		i += open
		if strings.HasPrefix(src[i:], "<!--") {
			end := strings.Index(src[i+4:], "-->")
			if end < 0 {
				break // the rest is a comment, as a browser reads it
			}
			i += 4 + end + 3
			continue
		}
		name := tagName(low[i+1:])
		if name == "" && !strings.HasPrefix(src[i+1:], "!") && !strings.HasPrefix(src[i+1:], "?") {
			text.add("<") // "under <$5", not a tag
			i++
			continue
		}
		end := strings.IndexByte(src[i:], '>')
		if end < 0 {
			break
		}
		attrs := low[i : i+end]
		closing := strings.HasPrefix(name, "/")
		i += end + 1
		switch bare := strings.TrimPrefix(name, "/"); {
		case joinedTags[bare]:
			continue
		case name == "sup" && centsAfter(text.String(), src[i:]):
			text.gap = 0
			text.add(".") // $4<sup>99</sup>
			continue
		case struckTags[bare]:
			text.space()
			if !closing && !missing[name] {
				if stop := strings.Index(low[i:], "</"+name+">"); stop >= 0 {
					i += stop
				} else {
					missing[name] = true
				}
			}
			continue
		case spacedTags[bare]:
			text.space()
			continue
		}
		text.line()
		if closing || !slices.Contains(rawTags, name) || missing[name] {
			continue
		}
		stop := strings.Index(low[i:], "</"+name)
		if stop < 0 {
			missing[name] = true
			continue
		}
		if name == "script" && strings.Contains(attrs, "application/ld+json") {
			extra.addHTML(src[i : i+stop])
			extra.line()
		}
		i += stop
	}
	if extra.Len() == 0 {
		return text.String()
	}
	return text.String() + "\n" + extra.String()
}

// centsAfter: a raised pair of digits right after a digit is a price's cents.
func centsAfter(before, after string) bool {
	digit := func(c byte) bool { return c >= '0' && c <= '9' }
	return before != "" && digit(before[len(before)-1]) && len(after) > 2 && digit(after[0]) && digit(after[1]) && after[2] == '<'
}

// tagName is the lower-case name a tag starts with, "/p" for a closing one,
// or "" when s doesn't start a tag.
func tagName(s string) string {
	n := 0
	if strings.HasPrefix(s, "/") {
		n = 1
	}
	from := n
	for n < len(s) && n < 20 && (s[n] >= 'a' && s[n] <= 'z' || n > from && s[n] >= '0' && s[n] <= '9') {
		n++
	}
	if n == from {
		return ""
	}
	return s[:n]
}

// asciiLower keeps every byte in place, which strings.ToLower does not.
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}
