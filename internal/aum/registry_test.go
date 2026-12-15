package aum

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func okTool(name, tier string) Tool {
	return Tool{
		Name: name, Tier: tier,
		Authorize: func(context.Context, Actor) error { return nil },
		Run: func(context.Context, Actor, json.RawMessage) (json.RawMessage, error) {
			return json.RawMessage(`{}`), nil
		},
		Verify: func(context.Context, Actor, json.RawMessage) error { return nil },
	}
}

func TestNewRegistryRules(t *testing.T) {
	noVerify := okTool("draft_tool", TierDraft)
	noVerify.Verify = nil
	noRun := okTool("x_tool", TierRead)
	noRun.Run = nil
	cases := map[string][]Tool{
		"bad name":         {okTool("Record Sale", TierRead)},
		"write tier":       {okTool("pay_bill", "write")},
		"draft no verify":  {noVerify},
		"no run":           {noRun},
		"duplicate":        {okTool("a_tool", TierRead), okTool("a_tool", TierRead)},
		"empty name":       {okTool("", TierRead)},
		"name too long":    {okTool("a"+strings.Repeat("b", 64), TierRead)},
		"leading digit":    {okTool("1tool", TierRead)},
		"commit tier":      {okTool("confirm_sale", "commit")},
		"approve tier":     {okTool("approve", "approve")},
		"empty tier":       {okTool("empty_tier", "")},
		"unknown sql tool": {okTool("sql", "sql")},
	}
	for name, tools := range cases {
		if _, err := NewRegistry(tools...); err == nil {
			t.Errorf("%s: registered", name)
		}
	}
	r, err := NewRegistry(okTool("b_tool", TierRead), okTool("a_tool", TierDraft))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(r.Names(), ","); got != "a_tool,b_tool" {
		t.Errorf("Names = %s", got)
	}
	if _, ok := r.Lookup("c_tool"); ok {
		t.Error("found an unregistered tool")
	}
}

// The registered sale tools never include confirming, cancelling or
// editing a draft: those stay a person's actions.
func TestSaleToolsAreDraftAndRead(t *testing.T) {
	r, err := NewRegistry(SaleTools(nil)...)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(r.Names(), ","); got != "record_sale,sale_draft_status" {
		t.Errorf("sale tools = %s", got)
	}
	for _, n := range r.Names() {
		tool, _ := r.Lookup(n)
		if tool.Tier != TierDraft && tool.Tier != TierRead {
			t.Errorf("%s has tier %s", n, tool.Tier)
		}
		for _, role := range []string{"", "store", "platform_admin", "viewer"} {
			if tool.Authorize(context.Background(), Actor{WorkspaceID: 1, UserID: 1, Role: role}) == nil {
				t.Errorf("%s allows role %q", n, role)
			}
		}
	}
}

func TestCanonicalAndKeys(t *testing.T) {
	a, err := canonical(json.RawMessage(`{ "b": 1,
		"a": [1, 2] }`))
	if err != nil {
		t.Fatal(err)
	}
	if string(a) != `{"b":1,"a":[1,2]}` {
		t.Errorf("canonical = %s", a)
	}
	for _, bad := range []string{``, `[]`, `null`, `"x"`, `{} {}`, `{`, `1`} {
		if _, err := canonical(json.RawMessage(bad)); err == nil {
			t.Errorf("canonical(%q) accepted", bad)
		}
	}
	if _, err := canonical(json.RawMessage(`{"a":"` + strings.Repeat("x", MaxInput) + `"}`)); err == nil {
		t.Error("oversized input accepted")
	}
	if inputHash("a", json.RawMessage(`{}`)) == inputHash("b", json.RawMessage(`{}`)) {
		t.Error("hash ignores the tool")
	}
	for k, want := range map[string]bool{
		"abcdefgh": true, "sale-2026-12-15T04:00:00Z#1": true, "short": false, "has space x": false,
		"tab\tkey12": false, strings.Repeat("k", 129): false, "ünicode-key": false,
	} {
		if validKey(k) != want {
			t.Errorf("validKey(%q) = %v", k, !want)
		}
	}
}
