package export

import "aumkeeper/internal/currency"

// moneyTables are the files that hold amounts of the business's money. Each
// gets a currency column. A file that is not in the export is skipped.
var moneyTables = map[string]bool{
	"accounting_bill_allocations": true, "accounting_lines": true, "accounting_opening_balances": true,
	"bank_deposit_matches": true, "bank_deposits": true, "card_settlements": true,
	"cash_drawer_days": true, "cash_drawer_movements": true, "income_and_expenses": true,
	"invoice_payments": true, "invoices": true, "menu_price_sources": true,
	"order_items": true, "orders": true, "parked_sales": true, "payroll_lines": true,
	"payroll_runs": true, "pickup_orders": true, "pickup_steps": true, "price_tiers": true,
	"pricing_checks": true, "product_packs": true, "products": true, "purchase_order_items": true,
	"sale_reversal_items": true, "sale_reversal_tenders": true, "sale_reversals": true,
	"staff": true, "stock_receipts": true, "supplier_bills": true,
	"workspace_target_changes": true, "workspace_targets": true,
}

// planTables hold what the business pays AumKeeper, which is always in US
// dollars (#1343).
var planTables = map[string]bool{"plan_orders": true, "subscription": true}

// withCurrency appends, as the last columns, the currency of each file that
// holds amounts, and the country and currency to the business's own record.
func withCurrency(tables []Table, in currency.Locale) []Table {
	code, country := currency.For(in.Currency).Code, in.Country
	if country == "" {
		country = currency.DefaultCountry
	}
	out := make([]Table, len(tables))
	for i, t := range tables {
		switch {
		case moneyTables[t.Name]:
			t = appendColumn(t, "currency", code)
		case planTables[t.Name]:
			t = appendColumn(t, "currency", currency.DefaultCode)
		case t.Name == "business":
			t = appendColumn(appendColumn(t, "country", country), "currency", code)
		}
		out[i] = t
	}
	return out
}

// appendColumn returns a copy of t with one more column holding value.
func appendColumn(t Table, name, value string) Table {
	t.Header = append(t.Header[:len(t.Header):len(t.Header)], name)
	rows := make([][]string, len(t.Rows))
	for i, r := range t.Rows {
		rows[i] = append(r[:len(r):len(r)], value)
	}
	t.Rows = rows
	return t
}
