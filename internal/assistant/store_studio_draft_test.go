package assistant

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestDecodeStoreStudioDraft(t *testing.T) {
	d, err := DecodeStoreStudioDraft(json.RawMessage(`{"display_name":" Neighborhood Mart ","description":"Fresh everyday essentials."}`))
	if err != nil || d.DisplayName != "Neighborhood Mart" {
		t.Fatalf("valid draft: %v %v", d, err)
	}
	for _, raw := range []string{
		`null`,
		`{"display_name":"","description":"text"}`,
		`{"display_name":"Shop","description":"<script>"}`,
		`{"display_name":"Shop","description":"text","enabled":true}`,
		`{"display_name":"Shop","description":"text","workspace_id":2}`,
		`{"display_name":"Shop","description":"text"} {}`,
		`{"display_name":"Shop","description":"\u0000"}`,
		`{"display_name":"` + strings.Repeat("a", 101) + `","description":"text"}`,
	} {
		if _, err := DecodeStoreStudioDraft(json.RawMessage(raw)); err == nil {
			t.Errorf("accepted invalid draft: %q", raw)
		}
	}
}
