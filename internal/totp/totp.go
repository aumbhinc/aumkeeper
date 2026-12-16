// Package totp checks authenticator app codes (RFC 6238: 30-second steps,
// six digits, HMAC-SHA1), the kind every common authenticator app makes.
package totp

import (
	"crypto/hmac"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// Period is the length of one step.
const Period = 30 * time.Second

// SecretSize is the secret length in bytes (160 bits, as RFC 4226
// recommends).
const SecretSize = 20

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

// Step is the step number for t.
func Step(t time.Time) int64 { return t.Unix() / int64(Period/time.Second) }

// Code is the six-digit code for one step.
func Code(secret []byte, step int64) string {
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(step))
	mac := hmac.New(sha1.New, secret)
	mac.Write(msg[:])
	sum := mac.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	n := binary.BigEndian.Uint32(sum[off:off+4]) & 0x7fffffff
	return fmt.Sprintf("%06d", n%1_000_000)
}

// Match returns the step that code belongs to, checking the current step
// and one either side (clock drift), or 0 and false. Steps at or before
// after are skipped, so an accepted code can't be used again.
func Match(secret []byte, code string, now time.Time, after int64) (int64, bool) {
	code = Normalize(code)
	if len(code) != 6 {
		return 0, false
	}
	cur := Step(now)
	var found int64
	for s := cur - 1; s <= cur+1; s++ {
		// Compare every candidate, so timing doesn't show which matched.
		if subtle.ConstantTimeCompare([]byte(Code(secret, s)), []byte(code)) == 1 && s > after && found == 0 {
			found = s
		}
	}
	return found, found != 0
}

// Normalize drops spaces and dashes people type or paste with a code.
func Normalize(code string) string {
	return strings.NewReplacer(" ", "", "-", "", "\t", "").Replace(strings.TrimSpace(code))
}

// Encode is the secret as authenticator apps show and accept it.
func Encode(secret []byte) string { return b32.EncodeToString(secret) }

// Grouped is the encoded secret in groups of four, easier to type.
func Grouped(secret []byte) string {
	s := Encode(secret)
	var parts []string
	for len(s) > 4 {
		parts = append(parts, s[:4])
		s = s[4:]
	}
	return strings.Join(append(parts, s), " ")
}

// URI is the otpauth:// link an authenticator app opens or scans.
func URI(issuer, account string, secret []byte) string {
	label := url.PathEscape(issuer) + ":" + url.PathEscape(account)
	q := url.Values{"secret": {Encode(secret)}, "issuer": {issuer}, "period": {"30"}, "digits": {"6"}, "algorithm": {"SHA1"}}
	return "otpauth://totp/" + label + "?" + q.Encode()
}
