package totp

import (
	"strings"
	"testing"
	"time"
)

// RFC 6238 appendix B, SHA-1, with the last six digits of each code.
func TestCodeMatchesRFC6238(t *testing.T) {
	secret := []byte("12345678901234567890")
	for _, c := range []struct {
		unix int64
		want string
	}{
		{59, "287082"}, {1111111109, "081804"}, {1111111111, "050471"},
		{1234567890, "005924"}, {2000000000, "279037"}, {20000000000, "353130"},
	} {
		if got := Code(secret, Step(time.Unix(c.unix, 0))); got != c.want {
			t.Errorf("t=%d: code %s, want %s", c.unix, got, c.want)
		}
	}
}

func TestMatchWindowAndReplay(t *testing.T) {
	secret := []byte("12345678901234567890")
	now := time.Unix(1234567890, 0)
	cur := Step(now)
	for _, d := range []int64{-1, 0, 1} {
		step, ok := Match(secret, Code(secret, cur+d), now, 0)
		if !ok || step != cur+d {
			t.Errorf("drift %d: got step %d ok %v", d, step, ok)
		}
	}
	if _, ok := Match(secret, Code(secret, cur+2), now, 0); ok {
		t.Error("a code two steps ahead must be refused")
	}
	if _, ok := Match(secret, Code(secret, cur-2), now, 0); ok {
		t.Error("a code two steps old must be refused")
	}
	if _, ok := Match(secret, Code(secret, cur), now, cur); ok {
		t.Error("a code already used must be refused")
	}
	code := Code(secret, cur)
	if _, ok := Match(secret, code[:3]+" "+code[3:], now, 0); !ok {
		t.Error("a code typed with a space must be accepted")
	}
	for _, bad := range []string{"", "12345", "1234567", "abcdef"} {
		if _, ok := Match(secret, bad, now, 0); ok {
			t.Errorf("%q must be refused", bad)
		}
	}
}

func TestURI(t *testing.T) {
	u := URI("AumKeeper", "owner@example.test", []byte("12345678901234567890"))
	for _, want := range []string{"otpauth://totp/AumKeeper:owner@example.test?", "secret=GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ", "issuer=AumKeeper"} {
		if !strings.Contains(u, want) {
			t.Errorf("URI %q lacks %q", u, want)
		}
	}
	if g := Grouped([]byte("12345678901234567890")); g != "GEZD GNBV GY3T QOJQ GEZD GNBV GY3T QOJQ" {
		t.Errorf("grouped %q", g)
	}
}
