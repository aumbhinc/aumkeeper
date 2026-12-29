package services

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
)

// lookup finds one id by any of its names; -1 when two share one.
type lookup map[string]int

func (l lookup) add(name string, id int) {
	k := nameKey(name)
	if k == "" {
		return
	}
	if have, ok := l[k]; ok && have != id {
		id = -1
	}
	l[k] = id
}

// planOrders turns lines into new open orders: the same thing New sale does
// for an order paid later. Prices, tax and stock come from AumKeeper, never
// the list, and past sales are refused: another register's sales don't
// belong among AumKeeper's own orders, stock and books (#1677).
func (s *ListImportService) planOrders(ctx context.Context, workspaceID int, plan *ListPlan, recs []listRec) error {
	// The same tax New sale would use, so the totals shown are the totals made.
	tax, err := s.Orders.SaleTax(ctx, workspaceID)
	if err != nil {
		return err
	}
	plan.TaxRate, plan.TaxInclusive = tax.Rate, tax.Inclusive
	customers, err := s.Customers.ListCustomers(ctx, workspaceID)
	if err != nil {
		return err
	}
	products, err := s.Products.ListProducts(ctx, workspaceID)
	if err != nil {
		return err
	}
	closed, err := s.closedNote(ctx, workspaceID)
	if err != nil {
		return err
	}
	today, err := s.Repo.CustomersWithListOrders(ctx, workspaceID, plan.Day)
	if err != nil {
		return err
	}
	who, whoName, level := lookup{}, map[int]string{}, map[int]string{}
	for _, c := range customers {
		if c.Status != domain.CustomerActive || c.WalkIn {
			continue
		}
		whoName[c.ID], level[c.ID] = CustomerName(c), c.PriceLevel
		for _, n := range []string{CustomerName(c), c.Company, c.Email, c.PhoneNumber} {
			who.add(n, c.ID)
		}
	}
	// Codes come before names, so a name can't hide a code.
	codes, titles, items := lookup{}, lookup{}, map[int]domain.Product{}
	for _, p := range products {
		if p.Status != domain.ProductStatusActive {
			continue
		}
		items[p.ID] = p
		titles.add(p.Name, p.ID)
		codes.add(p.SKU, p.ID)
		for _, b := range p.Barcodes {
			codes.add(b, p.ID)
		}
	}

	rowOf := map[string]int{}
	country := config.BusinessCountry(ctx)
	for _, rec := range recs {
		var customer, product, sku, quantity, date, ref, notes, problem string
		if rec.cols != nil {
			customer, product, sku, quantity = rec.get("customer"), rec.get("product"), rec.get("sku"), rec.get("quantity")
			date, ref, notes = rec.get("date"), rec.get("order"), rec.get("notes")
		} else {
			c := append(append([]string{}, rec.cells...), "", "", "", "")
			customer, product, quantity, date = c[0], c[1], c[2], c[3]
			if len(rec.cells) > 4 {
				problem = "Write the customer, product and quantity, with commas between them."
			}
		}
		fail := func(msg string) {
			if problem == "" {
				problem = msg
			}
		}

		o := domain.Order{WorkspaceID: workspaceID, Notes: notes, OrderDate: plan.Day}
		shown := customer
		switch key := nameKey(customer); {
		case key == "":
			fail("Enter the customer, or Walk-in.")
		case key == "walk-in" || key == "walk in" || key == "walk-in customer":
			o.WalkIn, shown = true, "Walk-in customer"
		default:
			id, ok := who[key]
			if !ok {
				if p, isPhone := s.phone(ctx, customer); isPhone {
					id, ok = who[nameKey(p)]
				}
			}
			switch {
			case !ok:
				fail("This customer is not in your customers. Add them first, or write Walk-in.")
			case id < 0:
				fail("More than one customer matches this name. Use their email instead.")
			default:
				o.CustomerID, shown = id, whoName[id]
			}
		}
		if date != "" {
			d, ok, bad := listDate(date, plan.Day, country)
			switch {
			case bad != "":
				fail(bad)
			case !ok:
				fail("The date can't be read. Write it such as 2026-12-31.")
			case d.Before(plan.Day):
				fail("This date has passed. This page adds new orders and takes their items out of stock, so past sales can't go in here.")
			case d.After(plan.Day.AddDate(0, 0, 7)) && !dayHasYear(date, plan.Day, country):
				// "12/24" on the 25th is a sale from yesterday, not next year's.
				fail("Write the year of this date too, such as 2026-12-31.")
			case d.After(plan.Day.AddDate(1, 0, 0)):
				fail("This date is more than a year away. Check it.")
			}
			if ok && bad == "" {
				o.OrderDate = d
			}
		}

		id, found := 0, false
		if sku != "" {
			id, found = codes[nameKey(sku)]
		} else if id, found = codes[nameKey(product)]; !found {
			id, found = titles[nameKey(product)]
		}
		what := product
		if what == "" {
			what = sku
		}
		switch {
		case what == "":
			fail("Enter the product.")
		case !found:
			fail(what + " is not among your active products. Use its name, SKU or barcode as it is in Products.")
		case id < 0:
			fail("More than one product is called " + what + ". Use its SKU or barcode.")
		default:
			what = items[id].Name
		}
		// A comma may mean thousands or decimals, so it is asked about and
		// never dropped: 3,00 is not 300.
		q, err := strconv.Atoi(strings.TrimSuffix(strings.TrimSuffix(quantity, ".00"), ".0"))
		if quantity == "" {
			fail("Enter the quantity.")
		} else if err != nil || q < 1 || q > MaxOrderQuantity {
			fail(fmt.Sprintf("Quantities must be whole numbers between 1 and %d, without a comma.", MaxOrderQuantity))
		}

		// Lines with the same order number, or else the same customer and
		// day, are one order.
		group := "r:" + nameKey(ref)
		if ref == "" {
			group = fmt.Sprintf("c:%d\n%t\n%s", o.CustomerID, o.WalkIn, o.OrderDate.Format(time.DateOnly))
			if o.CustomerID == 0 && !o.WalkIn {
				group += "\n" + nameKey(shown)
			}
		}
		i, ok := rowOf[group]
		if !ok {
			i = len(plan.Rows)
			rowOf[group] = i
			row := ListRow{Line: rec.line, Name: shown, Outcome: ListAdd, order: o, ref: nameKey(ref), dated: date != ""}
			if ref != "" {
				row.Details = append(row.Details, "Order "+ref)
			}
			row.Details = append(row.Details, o.OrderDate.Format("Mon, Jan 2, 2006"))
			plan.Rows = append(plan.Rows, row)
		}
		row := &plan.Rows[i]
		row.cells = append(row.cells, rec.cells)
		if q > 0 && err == nil {
			quantity = strconv.Itoa(q) // what will be sold, not what was typed
		}
		row.Details = append(row.Details, fmt.Sprintf("%s × %s", quantity, what))
		if ok {
			if row.order.CustomerID != o.CustomerID || row.order.WalkIn != o.WalkIn || !row.order.OrderDate.Equal(o.OrderDate) {
				fail("Order " + ref + " has more than one customer or date.")
			}
			if notes != "" && !strings.Contains(row.order.Notes, notes) {
				row.order.Notes = strings.TrimSpace(row.order.Notes + "\n" + notes)
			}
		}
		row.order.Items = append(row.order.Items, domain.OrderItem{ProductID: max(id, 0), Quantity: q})
		if problem != "" {
			// One bad line holds the whole order back: half an order is wrong.
			if row.Outcome != ListFix {
				row.Outcome, row.Reason = ListFix, ""
			}
			row.Reason = strings.TrimSpace(row.Reason + fmt.Sprintf(" Line %d: %s", rec.line, problem))
		}
	}

	left := map[int]int{}
	for i := range plan.Rows {
		row := &plan.Rows[i]
		if row.Outcome != ListAdd {
			continue
		}
		// The key is made from the order itself, so the same list sent again
		// that day, from this page or a new one, places nothing twice.
		row.order.ClientToken = orderListKey(row.order, row.ref, row.dated)
		placed, err := s.Orders.PlacedWith(ctx, workspaceID, row.order.ClientToken)
		if err != nil {
			return err
		}
		if placed != 0 {
			row.Outcome, row.Reason = ListSkip, "The same order was already added from a list. To repeat it, use New order."
			if row.ref != "" {
				row.Reason = "This customer's order with this number was already added from a list. If this is another order, or it has changed, use New order or give it a new number."
			}
			continue
		}
		need := map[int]int{}
		for _, it := range row.order.Items {
			need[it.ProductID] += it.Quantity
		}
		for id, n := range need {
			if _, ok := left[id]; !ok {
				left[id] = items[id].SellableStock()
			}
			if left[id] < n && row.Outcome == ListAdd {
				row.Outcome, row.Reason = ListFix, fmt.Sprintf("Not enough stock: only %d of %s left for this order.", max(left[id], 0), items[id].Name)
			}
		}
		if msg := closed(row.order.OrderDate); msg != "" && row.Outcome == ListAdd {
			row.Outcome, row.Reason = ListFix, msg
		}
		if row.Outcome != ListAdd {
			continue
		}
		lines := make([]domain.PriceLine, 0, len(row.order.Items))
		for _, it := range row.order.Items {
			p := items[it.ProductID]
			cents, _ := domain.SellPrice(p.Price, p.WholesalePrice, p.Tiers, level[row.order.CustomerID], it.Quantity)
			if cents == 0 {
				row.Notes = append(row.Notes, p.Name+" has a price of 0, so it is free in this order.")
			}
			lines = append(lines, domain.PriceLine{UnitCents: cents, Quantity: it.Quantity})
		}
		if _, t, err := domain.PriceSale(lines, domain.Discount{}, tax); err == nil {
			row.Total, row.HasTotal = t.Total, true
		}
		if today[row.order.CustomerID] {
			row.Notes = append(row.Notes, row.Name+" already has an order from a list today. Check that this isn't the same one with a line added.")
		}
		for id, n := range need {
			left[id] -= n
		}
	}
	return nil
}

func (s *ListImportService) phone(ctx context.Context, v string) (string, bool) {
	c := NormalizedCustomer(ctx, domain.Customer{PhoneNumber: v})
	return c.PhoneNumber, phoneLike(v)
}

// orderListKey is the order's one-time key. An order number says which order
// it is, so a numbered list sent again on another day, or with a line more,
// is still the same order; its day counts only when the list gives one.
// Without a number, the order is its customer, day and items.
func orderListKey(o domain.Order, ref string, dated bool) string {
	h := sha256.New()
	fmt.Fprintf(h, "%d|%t", o.CustomerID, o.WalkIn)
	if ref != "" {
		fmt.Fprintf(h, "|ref:%q", ref)
	}
	if ref == "" || dated {
		fmt.Fprintf(h, "|%s", o.OrderDate.Format(time.DateOnly))
	}
	if ref == "" {
		fmt.Fprintf(h, "|%q", o.Notes)
		for _, it := range o.Items {
			fmt.Fprintf(h, "|%d:%d", it.ProductID, it.Quantity)
		}
	}
	return "list-" + hex.EncodeToString(h.Sum(nil))[:40]
}
