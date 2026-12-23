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
	"regexp"
	"strings"
	"syscall"
	"time"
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
		"203.0.113.0/24", "240.0.0.0/4", "64:ff9b::/96", "64:ff9b:1::/48", "100::/64", "2001::/23", "2001:db8::/32", "2002::/16"} {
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

var (
	structured = regexp.MustCompile(`(?is)<script[^>]*application/ld\+json[^>]*>(.*?)</script\s*>`)
	hidden     = regexp.MustCompile(`(?is)<!--.*?-->|<script\b.*?</script\s*>|<style\b.*?</style\s*>|<svg\b.*?</svg\s*>|<noscript\b.*?</noscript\s*>|<template\b.*?</template\s*>|<head\b.*?</head\s*>`)
	inline     = regexp.MustCompile(`(?i)</?(?:a|b|i|em|strong|span|small|sup|sub|u|mark|font|abbr|wbr)\b[^>]*>`)
	tag        = regexp.MustCompile(`(?s)<[^>]*>`)
)

// Text is what a web page says, one line per block, with any structured menu
// data the page carries for search engines after it.
func Text(page []byte) string {
	src := strings.ToValidUTF8(string(page), " ")
	var extra []string
	for _, m := range structured.FindAllStringSubmatch(src, 20) {
		extra = append(extra, m[1])
	}
	src = hidden.ReplaceAllString(src, "\n")
	src = tag.ReplaceAllString(inline.ReplaceAllString(src, " "), "\n")
	var lines []string
	for _, l := range strings.Split(html.UnescapeString(src), "\n") {
		if l = strings.Join(strings.Fields(l), " "); l != "" {
			lines = append(lines, l)
		}
	}
	return strings.Join(append(lines, extra...), "\n")
}
