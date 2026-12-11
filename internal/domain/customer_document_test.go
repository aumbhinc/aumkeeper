package domain

import (
	"testing"
	"time"
)

func TestResaleStatus(t *testing.T) {
	today := time.Date(2026, 12, 10, 15, 0, 0, 0, time.UTC)
	day := func(d int) *time.Time { v := time.Date(2026, 12, 10+d, 0, 0, 0, 0, time.UTC); return &v }
	now := time.Now()
	cert := func(expires *time.Time, verified bool) CustomerDocument {
		d := CustomerDocument{Kind: DocResaleCertificate, ExpiresOn: expires}
		if verified {
			d.VerifiedAt = &now
		}
		return d
	}
	cases := []struct {
		name string
		docs []CustomerDocument
		want string
	}{
		{"nothing", nil, ResaleMissing},
		{"other kinds only", []CustomerDocument{{Kind: DocW9, VerifiedAt: &now}}, ResaleMissing},
		{"unverified", []CustomerDocument{cert(day(90), false)}, ResaleUnverified},
		{"verified, no expiry", []CustomerDocument{cert(nil, true)}, ResaleOK},
		{"verified, expires today is still valid", []CustomerDocument{cert(day(0), true)}, ResaleExpiring},
		{"verified, expires in 30 days", []CustomerDocument{cert(day(30), true)}, ResaleExpiring},
		{"verified, expires in 31 days", []CustomerDocument{cert(day(31), true)}, ResaleOK},
		{"expired yesterday", []CustomerDocument{cert(day(-1), true)}, ResaleExpired},
		{"best one wins", []CustomerDocument{cert(day(-1), true), cert(day(400), true), cert(nil, false)}, ResaleOK},
	}
	for _, c := range cases {
		if got := ResaleStatus(c.docs, today); got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}
}
