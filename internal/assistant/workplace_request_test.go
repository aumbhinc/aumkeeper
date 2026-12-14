package assistant

import (
	"strings"
	"testing"
)

func TestValidateWorkplaceProposal(t *testing.T) {
	for _, capability := range []string{"browser", "computer", "files", "communications"} {
		if err := ValidateWorkplaceProposal(WorkplaceProposal{capability, "Prepare a business report"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []WorkplaceProposal{
		{"shell", "run command"},
		{"browser", ""},
		{"files", "   "},
		{"communications", "send\x00message"},
		{"computer", strings.Repeat("a", 1001)},
		{"browser", string([]byte{255})},
	} {
		if err := ValidateWorkplaceProposal(p); err == nil {
			t.Errorf("accepted invalid proposal: %q", p.Capability)
		}
	}
}
