package domain

import (
	"testing"
	"time"
)

func TestKindStatuses(t *testing.T) {
	today := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	past := today.AddDate(0, -1, 0)
	future := today.AddDate(1, 0, 0)
	verified := &today
	cases := []struct {
		name      string
		docs      []CustomerDocument
		requested map[string]bool
		want      map[string]string
	}{
		{
			name: "nothing on file",
			want: map[string]string{DocResaleCertificate: KindMissing, DocW9: KindMissing},
		},
		{
			name:      "request open for w9 only",
			requested: map[string]bool{DocW9: true},
			want:      map[string]string{DocW9: KindRequested, DocResaleCertificate: KindMissing},
		},
		{
			name: "uploaded but not checked",
			docs: []CustomerDocument{{Kind: DocResaleCertificate, ExpiresOn: &future}},
			want: map[string]string{DocResaleCertificate: KindReceived},
		},
		{
			name: "verified and not expired",
			docs: []CustomerDocument{{Kind: DocResaleCertificate, ExpiresOn: &future, VerifiedAt: verified}},
			want: map[string]string{DocResaleCertificate: KindVerified},
		},
		{
			name:      "expired on file with a new request open",
			docs:      []CustomerDocument{{Kind: DocResaleCertificate, ExpiresOn: &past, VerifiedAt: verified}},
			requested: map[string]bool{DocResaleCertificate: true},
			want:      map[string]string{DocResaleCertificate: KindRequested},
		},
		{
			name: "only expired on file",
			docs: []CustomerDocument{{Kind: DocResaleCertificate, ExpiresOn: &past, VerifiedAt: verified}},
			want: map[string]string{DocResaleCertificate: KindExpired},
		},
		{
			name: "a verified copy beats an older unverified one",
			docs: []CustomerDocument{
				{Kind: DocResaleCertificate, ExpiresOn: &future},
				{Kind: DocResaleCertificate, ExpiresOn: &future, VerifiedAt: verified},
			},
			want: map[string]string{DocResaleCertificate: KindVerified},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := map[string]string{}
			for _, s := range KindStatuses(tc.docs, tc.requested, today) {
				got[s.Kind] = s.Status
			}
			for kind, want := range tc.want {
				if got[kind] != want {
					t.Errorf("%s: got %q, want %q", kind, got[kind], want)
				}
			}
		})
	}
}

func TestKindStatusesSkipsOtherAndKeepsOrder(t *testing.T) {
	got := KindStatuses(nil, nil, time.Now())
	for _, s := range got {
		if s.Kind == DocOther {
			t.Fatal("free-form other documents should not be in the checklist")
		}
	}
	if len(got) != len(CustomerDocKinds)-1 || got[0].Kind != DocResaleCertificate {
		t.Fatalf("unexpected checklist: %+v", got)
	}
}

func TestNextActionEmptyWhenDone(t *testing.T) {
	if NextAction(KindVerified) != "" {
		t.Fatal("verified needs no action")
	}
	if NextAction(KindMissing) == "" {
		t.Fatal("missing needs an action")
	}
}
