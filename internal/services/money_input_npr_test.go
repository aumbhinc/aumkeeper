package services

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
)

func TestParseTiersIn(t *testing.T) {
	npr := currency.For("NPR")
	for in, want := range map[string]string{
		"":                               "[]",
		"10+ 11.50":                      "[{10 11.5}]",
		"10+ Rs 1,250\r\n24: 1,000":      "[{10 1250} {24 1000}]",
		"10 = Rs. 1,23,456.50, 24+ रु 5": "[{10 123456.5} {24 5}]",
		"10+ 5,":                         "[{10 5}]",
	} {
		if tiers, err := ParseTiersIn(npr, in); err != nil || fmt.Sprint(tiers) != want {
			t.Errorf("%q = %v, %v; want %s", in, tiers, err, want)
		}
	}
	if _, err := ParseTiersIn(npr, "10+ $11.50"); !errors.As(err, new(*currency.InputError)) {
		t.Errorf("dollars in a rupee business: %v", err)
	}
	for _, in := range []string{"10+", "ten for 1", "Rs 5", "10+ 5,20+ 4"} {
		if tiers, err := ParseTiersIn(npr, in); err == nil {
			t.Errorf("%q = %v, want refused", in, tiers)
		}
	}
	if tiers, err := ParseTiersIn(currency.For(""), "10 1,20 2"); err != nil || fmt.Sprint(tiers) != "[{10 1} {20 2}]" {
		t.Errorf("a US business's tiers changed: %v, %v", tiers, err)
	}
}

// An import never takes one currency's prices as another's.
func TestImportReadsTheBusinessCurrency(t *testing.T) {
	src := []byte("name,sku,price,cost\n" +
		"Tea,T1,\"Rs 1,23,456.50\",रु १००\n" +
		"Mug,M1,$50,20\n" +
		"Cup,C1,50,US$ 20\n")
	repo := &fakeProductRepo{}
	plan, err := NewProductService(repo).InCurrency(currency.For("NPR")).PlanImport(context.Background(), 1, src)
	if err != nil || len(plan.Rows) != 3 {
		t.Fatalf("%+v %v", plan, err)
	}
	if p := plan.Rows[0].product; plan.Rows[0].Outcome != ImportCreate || p.Price != 123456.5 || p.Cost != 100 {
		t.Errorf("rupee row: %+v", plan.Rows[0])
	}
	for i, label := range map[int]string{1: "Price: ", 2: "Cost: "} {
		row := plan.Rows[i]
		if row.Outcome != ImportError || !strings.HasPrefix(row.Reason, label+"Amounts here are in Rs, not $.") {
			t.Errorf("dollar row: %+v", row)
		}
	}
	res, err := NewProductService(repo).InCurrency(currency.For("NPR")).CommitImport(context.Background(), 1, src, domain.User{})
	if err != nil || res.Created != 1 || res.Failed != 2 {
		t.Errorf("commit: %+v %v", res, err)
	}
}
