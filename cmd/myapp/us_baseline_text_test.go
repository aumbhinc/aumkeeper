package main

import (
	"bytes"
	"compress/zlib"
	"fmt"
	"html"
	"io"
	"regexp"
	"strings"
	"testing"

	"aumkeeper/internal/mail"
)

// This file turns pages, PDFs and emails into the plain text that
// TestUSBaseline compares. See us_baseline_test.go.

var (
	baselineHidden = regexp.MustCompile(`(?is)<script\b.*?</script>|<style\b.*?</style>|<!--.*?-->|<svg\b.*?</svg>`)
	baselineTag    = regexp.MustCompile(`(?s)<(/?)([a-zA-Z][a-zA-Z0-9]*)((?:"[^"]*"|'[^']*'|[^>"'])*)>`)
	baselineAttr   = regexp.MustCompile(`([a-zA-Z][-a-zA-Z0-9]*)="([^"]*)"`)
	// baselineMoney finds an amount or a currency's name: a sign, a code, or
	// a number with two decimals and no sign, as in a field.
	baselineMoney  = regexp.MustCompile(`\$|[0-9]\.[0-9]{2}\b|\b(?:USD|NPR|Rs)\b|रु`)
	baselineLetter = regexp.MustCompile(`\pL{2,}`)
)

// baselineCells are elements whose text is one value in a row.
var baselineCells = map[string]bool{"td": true, "th": true, "dd": true}

// baselineInline are elements that don't start a new line.
var baselineInline = map[string]bool{"a": true, "abbr": true, "b": true, "em": true, "i": true, "kbd": true, "output": true, "small": true, "span": true, "strong": true, "sup": true, "u": true}

// pageMoney lists every amount a page shows, one per line, with the words
// around it. An amount that stands alone gets the line before it as its
// label: "Net sales | $12.00". Text without an amount is left out, so
// rewording or restyling a page doesn't change its baseline. Amounts in
// attributes, such as a field's value, are listed as "@value: 12.00".
func pageMoney(page string) string {
	page = baselineHidden.ReplaceAllString(page, " ")
	var b strings.Builder
	at := 0
	for _, m := range baselineTag.FindAllStringSubmatchIndex(page, -1) {
		b.WriteString(page[at:m[0]])
		at = m[1]
		name, attrs := strings.ToLower(page[m[4]:m[5]]), page[m[6]:m[7]]
		switch closing := m[2] != m[3]; {
		case baselineCells[name] && !closing:
			b.WriteString(" | ")
		case baselineCells[name], baselineInline[name]:
			b.WriteString(" ")
		default:
			b.WriteString("\n")
		}
		hidden := strings.Contains(attrs, `type="hidden"`)
		for _, a := range baselineAttr.FindAllStringSubmatch(attrs, -1) {
			key, value := a[1], html.UnescapeString(a[2])
			switch {
			case key == "class", key == "style", key == "href", key == "src", key == "action", key == "id", key == "min", key == "step", key == "data-example",
				key == "value" && hidden, len(value) > 300, !baselineMoney.MatchString(value):
				continue
			}
			fmt.Fprintf(&b, "\n@%s: %s\n", key, value)
		}
	}
	b.WriteString(page[at:])

	var out []string
	label := ""
	for _, line := range strings.Split(html.UnescapeString(b.String()), "\n") {
		line = strings.Trim(strings.Join(strings.Fields(line), " "), "| ")
		if line == "" {
			continue
		}
		switch {
		case strings.HasPrefix(line, "@"):
			out = append(out, line)
			continue // not text someone reads as a label
		case !baselineMoney.MatchString(line):
		case !baselineLetter.MatchString(line) && label != "":
			if n := len(out); n > 0 && out[n-1] == label {
				out = out[:n-1] // the label has an amount too: "2 × $10.00"
			}
			out = append(out, label+" | "+line)
			continue // the next amount alone has the same label
		default:
			out = append(out, line)
		}
		if baselineLetter.MatchString(line) {
			label = line
		}
	}
	return strings.Join(out, "\n")
}

var (
	pdfStream = regexp.MustCompile(`(?s)stream\r?\n(.*?)\r?\nendstream`)
	pdfText   = regexp.MustCompile(`(?s)BT ([-0-9.]+) ([-0-9.]+) Td \(((?:[^()\\]|\\.)*)\)\s*Tj`)
	pdfEscape = regexp.MustCompile(`(?s)\\(.)`)
)

// pdfWords returns the text of a PDF made by fpdf, in drawing order. Text
// drawn one after the other at the same height is joined with " | ".
func pdfWords(t *testing.T, data []byte) string {
	t.Helper()
	var b strings.Builder
	last := ""
	for _, s := range pdfStream.FindAllSubmatch(data, -1) {
		content := s[1]
		if z, err := zlib.NewReader(bytes.NewReader(content)); err == nil {
			if content, err = io.ReadAll(z); err != nil {
				t.Fatalf("read PDF page: %v", err)
			}
		}
		for _, m := range pdfText.FindAllSubmatch(content, -1) {
			text := strings.TrimSpace(fromWindows1252(pdfEscape.ReplaceAll(m[3], []byte("$1"))))
			if text == "" {
				continue
			}
			if height := string(m[2]); height == last {
				b.WriteString(" | ")
			} else {
				b.WriteString("\n")
				last = height
			}
			b.WriteString(text)
		}
		last = "" // the next page starts a line
	}
	if b.Len() == 0 {
		t.Fatal("found no text in the PDF")
	}
	return strings.TrimSpace(b.String())
}

// fromWindows1252 decodes the encoding of the PDF's built-in fonts. The
// bytes 0x80 to 0x9f are the only ones that differ from Unicode.
func fromWindows1252(b []byte) string {
	const high = "€\u0081‚ƒ„…†‡ˆ‰Š‹Œ\u008dŽ\u008f\u0090‘’“”•–—˜™š›œ\u009džŸ"
	special := []rune(high)
	var out strings.Builder
	for _, c := range b {
		if c >= 0x80 && c <= 0x9f {
			out.WriteRune(special[c-0x80])
			continue
		}
		out.WriteRune(rune(c))
	}
	return out.String()
}

// mailText is an email as its reader sees it, with the names of its
// attachments.
func mailText(m mail.Message) string {
	var b strings.Builder
	fmt.Fprintf(&b, "To: %s\nFrom name: %s\nReply to: %s\nSubject: %s\n", m.To, m.FromName, m.ReplyTo, m.Subject)
	for _, a := range m.Attachments {
		fmt.Fprintf(&b, "Attachment: %s (%s)\n", a.Name, a.ContentType)
	}
	b.WriteString("\n" + strings.TrimSpace(m.Body))
	return b.String()
}

const (
	baselineMonth = `(?:Jan(?:uary)?|Feb(?:ruary)?|Mar(?:ch)?|Apr(?:il)?|May|June?|July?|Aug(?:ust)?|Sep(?:t(?:ember)?)?|Oct(?:ober)?|Nov(?:ember)?|Dec(?:ember)?)`
	baselineDay   = `(?:Mon(?:day)?|Tue(?:s(?:day)?)?|Wed(?:nesday)?|Thu(?:rs(?:day)?)?|Fri(?:day)?|Sat(?:urday)?|Sun(?:day)?)`
)

// baselineMoving are the parts that differ from run to run. What replaces
// them keeps their kind visible, so a date that disappears still shows.
var baselineMoving = []struct {
	re   *regexp.Regexp
	with string
}{
	{regexp.MustCompile(`([?&]t=)[-_A-Za-z0-9%]+`), "${1}<secret>"},
	{regexp.MustCompile(`\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`), "<id>"},
	{regexp.MustCompile(`\b[0-9]{4}-[0-9]{2}-[0-9]{2}\b`), "<date>"},
	{regexp.MustCompile(`\b` + baselineMonth + `\.? [0-9]{1,2}(?:, [0-9]{4})?\b`), "<date>"},
	{regexp.MustCompile(`\b` + baselineDay + `\b`), "<day>"},
	{regexp.MustCompile(`\b[0-9]{1,2}:[0-9]{2} ?(?:AM|PM|am|pm)\b`), "<time>"},
}

func steadyText(s string) string {
	for _, m := range baselineMoving {
		s = m.re.ReplaceAllString(s, m.with)
	}
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], " \t")
	}
	return strings.TrimSpace(strings.Join(lines, "\n")) + "\n"
}

// The baseline is only worth something if a changed symbol, a changed
// grouping and a lost amount each show up in it.
func TestPageMoney(t *testing.T) {
	const page = `<style>.a{margin:0.25px}</style><h1>Sale for you</h1>
		<div class="kpi"><div class="label">Net sales</div><div class="value">$1,234.50</div><div class="sub">2 orders</div></div>
		<div class="row"><span>Rent</span><span class="num">−$20.00</span></div>
		<table><tr><th>Tea</th><td>2</td><td>$20.00</td></tr></table>
		<p>Tea · 2 × $10.00</p><p>$20.00</p><dl><div><dt>Sales tax</dt><dd>$1.65</dd></div></dl>
		<input type="hidden" value="9.99"><input name="price" value="10.00"><button aria-label="Charge $5.00">Charge</button>
		<script>var x = "$3.00";</script><p>Cost ($)</p><p>Nothing here</p>`
	const want = "Net sales | $1,234.50\nRent −$20.00\nTea | 2 | $20.00\nTea · 2 × $10.00 | $20.00\nSales tax | $1.65\n@value: 10.00\n@aria-label: Charge $5.00\nCost ($)"
	if got := pageMoney(page); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	for _, change := range [][2]string{{"$1,234.50", "Rs 1,234.50"}, {"$1,234.50", "$1234.50"}, {"$1.65", ""}, {`value="10.00"`, `value="10"`}} {
		if pageMoney(strings.Replace(page, change[0], change[1], 1)) == want {
			t.Errorf("changing %q to %q went unnoticed", change[0], change[1])
		}
	}
	const moving = "Due December 3, 2026, last Tuesday at 4:05 PM (2026-12-03). /order?t=ab-C_1"
	if got := steadyText(moving); got != "Due <date>, last <day> at <time> (<date>). /order?t=<secret>\n" {
		t.Errorf("steadyText = %q", got)
	}
}
