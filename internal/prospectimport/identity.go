package prospectimport

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode"
)

// MaxDraftBytes bounds an uploaded draft file.
const MaxDraftBytes = 512 << 10

// Parse reads one reviewed draft from JSON and validates it. Unknown fields
// are refused, so a misspelt field cannot be silently dropped.
//
// Real businesses' drafts are kept out of this public repository (#1255):
// an admin uploads them from a private source. Only synthetic fixtures live
// under testdata.
func Parse(raw []byte) (Draft, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return Draft{}, errors.New("draft is empty")
	}
	if len(raw) > MaxDraftBytes {
		return Draft{}, fmt.Errorf("draft is larger than %d bytes", MaxDraftBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var d Draft
	if err := dec.Decode(&d); err != nil {
		return Draft{}, fmt.Errorf("draft is not valid JSON: %w", err)
	}
	// Anything after the one object, even a stray brace, is refused.
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Draft{}, errors.New("draft must be exactly one business, with nothing after it")
	}
	return d, d.Validate()
}

// Identity is the stable key of the business and location a draft
// describes: its name and address, compared without case, spacing or
// punctuation. Two locations of one business have different identities; the
// same location typed twice has one. A prepared prospect keeps the identity
// it was created with, even if an admin later edits its name or address.
func (d Draft) Identity() string {
	return IdentityOf(d.Name, d.Address)
}

// IdentityOf is Identity for a name and address.
func IdentityOf(name, address string) string {
	h := sha256.Sum256([]byte(identityPart(name) + "\x00" + identityPart(address)))
	return hex.EncodeToString(h[:16])
}

// NameToken is the longest run of ASCII letters and digits in the lowercased
// name, or "" when there is none. Every name with the same identity contains
// it, so a database can use it to narrow candidates before IdentityOf
// decides.
func NameToken(name string) string {
	best, cur := "", strings.Builder{}
	flush := func() {
		if cur.Len() > len(best) {
			best = cur.String()
		}
		cur.Reset()
	}
	for _, r := range strings.ToLower(name) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			cur.WriteRune(r)
			continue
		}
		flush()
	}
	flush()
	return best
}

func identityPart(s string) string {
	var b strings.Builder
	space := false
	for _, r := range strings.ToLower(s) {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			if space && b.Len() > 0 {
				b.WriteByte(' ')
			}
			space = false
			b.WriteRune(r)
		default:
			space = true
		}
	}
	return b.String()
}
