package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

// An acceptance stores only the version, so the version must always mean the
// same words. Changing the text needs a new version and a new hash here.
func TestAssignmentTermsVersionPinsText(t *testing.T) {
	pinned := map[string]string{"2026-12-24": "ffdcb6b7b1270b7e1fe58784283255fb518dbc0665b68f0d8cf736833b7dc355"}
	h := sha256.Sum256([]byte(AssignmentTermsNotice + "\n" + strings.Join(AssignmentTerms, "\n")))
	if got := hex.EncodeToString(h[:]); pinned[AssignmentTermsVersion] != got {
		t.Fatalf("terms %s hash to %s; a changed text needs a new version", AssignmentTermsVersion, got)
	}
}
