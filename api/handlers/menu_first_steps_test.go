package handlers

import (
	"testing"

	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// #1296: a restaurant's first-sale card and tour use menu words; links,
// progress and other businesses' words stay the same.
func TestMenuFirstSteps(t *testing.T) {
	v := &render.DashboardView{FirstSaleShow: true, FirstSaleHref: "/addproduct?next=order", FirstSaleLabel: "Add your first product"}
	v.Tour = firstSaleTourView(repository.FirstSaleTour{NewBusiness: true, HasProduct: true})
	retail := *v.Tour
	retail.Steps = append([]render.SetupStep(nil), v.Tour.Steps...)
	menuFirstSteps(v)

	if v.FirstSaleLabel != "Add your first menu item" || v.FirstSaleHref != "/addproduct?next=order" || v.FirstSaleHint == "" {
		t.Errorf("first-sale card: %q %q %q", v.FirstSaleLabel, v.FirstSaleHref, v.FirstSaleHint)
	}
	want := []string{"Add your first menu item", "Ring up an order", "See your order in your sales list"}
	for i, s := range v.Tour.Steps {
		if s.Label != want[i] || s.Href != retail.Steps[i].Href || s.Done != retail.Steps[i].Done {
			t.Errorf("tour step %d = %+v; want label %q with retail link and progress %+v", i, s, want[i], retail.Steps[i])
		}
	}
	if !v.Tour.Menu || v.Tour.Done != retail.Done || v.Tour.Next != retail.Next {
		t.Errorf("tour: menu %v, done %d next %d; want true, %d, %d", v.Tour.Menu, v.Tour.Done, v.Tour.Next, retail.Done, retail.Next)
	}

	sell := &render.DashboardView{FirstSaleShow: true, FirstSaleHref: "/addorder", FirstSaleLabel: "Make your first sale"}
	menuFirstSteps(sell)
	if sell.FirstSaleLabel != "Ring up your first order" || sell.FirstSaleHref != "/addorder" {
		t.Errorf("after the first item: %q %q", sell.FirstSaleLabel, sell.FirstSaleHref)
	}
	if retail.Steps[0].Label != "Add your first product" || retail.Menu {
		t.Errorf("retail tour changed: %+v", retail)
	}
}
