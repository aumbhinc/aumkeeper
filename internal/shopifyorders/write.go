package shopifyorders

import (
	"encoding/csv"
	"strconv"
	"strings"
)

// Write writes orders as a file Read understands. It has only what is used,
// so an address or a payment reference in the original doesn't travel back
// and forth with the check page. An order with a problem is left out.
func Write(orders []Order) string {
	head := make([]string, len(columns))
	for i, c := range columns {
		head[i] = c.names[0]
	}
	var b strings.Builder
	w := csv.NewWriter(&b)
	_ = w.Write(head)
	money := func(c *int64) string {
		if c == nil {
			return ""
		}
		return Plain(*c)
	}
	for _, o := range orders {
		if len(o.Problems) > 0 {
			continue
		}
		for i, l := range o.Lines {
			v := map[string]string{"number": o.Number, "quantity": strconv.Itoa(l.Quantity), "title": l.Name, "price": Plain(l.Unit),
				"sku": l.SKU, "barcode": l.Barcode}
			if l.Discount != 0 {
				v["linediscount"] = Plain(l.Discount)
			}
			if l.NotTaxable {
				v["taxable"] = "false"
			}
			if i == 0 {
				for f, s := range map[string]string{"email": o.Email, "payment": o.Payment, "fulfillment": o.Fulfillment, "currency": o.Currency,
					"subtotal": money(o.Subtotal), "shipping": money(o.Shipping), "tax": money(o.Tax), "total": money(o.Total), "discount": money(o.Discount),
					"created": o.Created, "company": o.Company, "customer": o.Name, "phone": o.Phone, "street": o.Street, "city": o.City,
					"state": o.State, "zip": o.Zip, "notes": o.Notes, "status": o.Status, "invoicesent": o.InvoiceSent} {
					v[f] = s
				}
			}
			rec := make([]string, len(columns))
			for j, c := range columns {
				rec[j] = v[c.field]
			}
			_ = w.Write(rec)
		}
	}
	w.Flush()
	return b.String()
}

// Plain writes cents as a plain amount, "1118.29".
func Plain(c int64) string {
	return strconv.FormatInt(c/100, 10) + "." + strconv.FormatInt(c%100+100, 10)[1:]
}
