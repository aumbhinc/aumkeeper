package handlers

import (
	"bytes"
	"strings"
	"testing"

	"aumkeeper/internal/repository"
)

// The "Edit my website" link (#1223) appears only when the view says the
// visitor is the store's owner.
func TestStorefrontOwnerEditLink(t *testing.T) {
	for _, owner := range []bool{false, true} {
		v := storefrontView{Store: repository.Storefront{Slug: "demo", DisplayName: "Demo"}, OwnerEdit: owner}
		v.applyTheme(v.Store.Theme)
		var buf bytes.Buffer
		if err := commercePages.ExecuteTemplate(&buf, "storefront.html", v); err != nil {
			t.Fatal(err)
		}
		has := strings.Contains(buf.String(), `href="/online-store/design">Edit my website</a>`)
		if has != owner {
			t.Fatalf("owner=%v: link shown=%v", owner, has)
		}
	}
}
