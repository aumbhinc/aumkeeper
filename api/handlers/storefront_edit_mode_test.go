package handlers

// Edit Mode shell on the owner's own storefront (#1225): offered only to
// the store's owner with AUM_DIRECT on, open only on ?edit=1, with a
// persistent bar and a way out. Customers, staff and other businesses get
// no edit controls, whatever they put in the address.

import (
	"bytes"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"aumkeeper/internal/repository"
)

// AUM_DIRECT defaults off: unset, empty or any value but "on" keeps Edit
// Mode off (#1225).
func TestDirectEditDefaultsOff(t *testing.T) {
	t.Setenv("AUM_DIRECT", "")
	os.Unsetenv("AUM_DIRECT")
	if DirectEditEnabled() {
		t.Fatal("AUM_DIRECT unset must leave Edit Mode off")
	}
	for v, want := range map[string]bool{"": false, "off": false, "ON": false, "1": false, "true": false, " on": false, "on": true} {
		t.Setenv("AUM_DIRECT", v)
		if got := DirectEditEnabled(); got != want {
			t.Errorf("AUM_DIRECT=%q: enabled=%v, want %v", v, got, want)
		}
	}
}

func TestDirectEditState(t *testing.T) {
	defer func(v bool) { DirectEdit = v }(DirectEdit)
	cases := []struct {
		on, owner      bool
		query          string
		offer, editing bool
	}{
		{on: false, owner: true, query: "?edit=1"},      // switched off: nothing, even for the owner
		{on: true, owner: false, query: "?edit=1"},      // customer, staff, other business: ignored
		{on: true, owner: false, query: ""},             //
		{on: true, owner: true, query: "", offer: true}, // owner: offered, not open
		{on: true, owner: true, query: "?edit=1", offer: true, editing: true},
		{on: true, owner: true, query: "?edit=yes", offer: true}, // only edit=1 opens it
	}
	for _, c := range cases {
		DirectEdit = c.on
		offer, editing := directEditState(httptest.NewRequest("GET", "/shop/demo"+c.query, nil), c.owner)
		if offer != c.offer || editing != c.editing {
			t.Errorf("on=%v owner=%v %q: offer=%v editing=%v, want %v %v", c.on, c.owner, c.query, offer, editing, c.offer, c.editing)
		}
	}
}

func TestStorefrontEditModeShell(t *testing.T) {
	render := func(v storefrontView) string {
		t.Helper()
		v.Store = repository.Storefront{Slug: "demo", DisplayName: "Demo"}
		v.ExitHref = "/shop/demo"
		v.applyTheme(v.Store.Theme)
		var buf bytes.Buffer
		if err := commercePages.ExecuteTemplate(&buf, "storefront.html", v); err != nil {
			t.Fatal(err)
		}
		return buf.String()
	}
	const (
		bar   = `aria-label="Edit mode"`
		enter = `href="?edit=1">Edit my store</a>`
		exit  = `href="/shop/demo">Exit edit mode</a>`
	)

	// A customer (or anyone who isn't the owner) sees no edit control.
	if b := render(storefrontView{}); strings.Contains(b, bar) || strings.Contains(b, enter) || strings.Contains(b, "Edit my website") {
		t.Errorf("customer sees edit controls")
	}
	// The owner with Edit Mode switched off keeps only today's link.
	if b := render(storefrontView{OwnerEdit: true}); strings.Contains(b, enter) || strings.Contains(b, bar) || !strings.Contains(b, "Edit my website") {
		t.Errorf("owner with Edit Mode off: wrong controls")
	}
	// Offered: the owner can enter it.
	if b := render(storefrontView{OwnerEdit: true, CanEditDirect: true}); !strings.Contains(b, enter) || strings.Contains(b, bar) {
		t.Errorf("owner offered Edit Mode: enter=%v bar=%v", strings.Contains(b, enter), strings.Contains(b, bar))
	}
	// Open: the bar says customers can't see changes, has a way out, and
	// the page isn't indexed.
	b := render(storefrontView{OwnerEdit: true, CanEditDirect: true, EditMode: true})
	for _, want := range []string{bar, "Editing. Customers can't see changes yet.", exit, `href="/online-store/design">Store design</a>`, `<meta name="robots" content="noindex">`} {
		if !strings.Contains(b, want) {
			t.Errorf("edit mode page lacks %q", want)
		}
	}
	if strings.Contains(b, enter) {
		t.Errorf("edit mode still offers to enter edit mode")
	}
}
