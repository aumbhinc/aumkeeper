package aum

import (
	"encoding/json"
	"strings"
	"testing"
)

// An Aum Influencer (#1196) is the display name for the person who runs
// tools under an owner's grant. The stored role and the grant's JSON field
// keep their names so existing grants, refusals, audit rows and API
// clients keep working, and authorization is unchanged.
func TestInfluencerKeepsStoredGrantIdentifiers(t *testing.T) {
	if RoleSpecialist != "specialist" {
		t.Fatalf("RoleSpecialist = %q, want the stored value %q", RoleSpecialist, "specialist")
	}
	b, err := json.Marshal(Grant{SpecialistID: 7})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"specialist_id":7`) {
		t.Fatalf("grant JSON = %s, want the specialist_id field kept", b)
	}
}
