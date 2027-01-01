package export

import "aumkeeper/internal/currency"

// moneyTables are the files that hold amounts of the business's money. Each
// gets a currency column.
var moneyTables = map[string]bool{
	"accounting_bill_allocations": true, "accounting_lines": true, "accounting_opening_balances": true,
	"advice_decisions": true, "bank_deposit_matches": true, "bank_deposits": true, "card_settlements": true,
	"cash_drawer_days": true, "cash_drawer_movements": true, "income_and_expenses": true, "imported_orders": true, "imported_order_lines": true,
	"invoice_payments": true, "invoices": true, "menu_price_sources": true,
	"order_item_ingredients": true, "order_items": true, "orders": true, "parked_sales": true, "payroll_lines": true,
	"payroll_runs": true, "pickup_orders": true, "pickup_steps": true, "price_tiers": true,
	"pricing_checks": true, "product_packs": true, "products": true, "purchase_order_items": true,
	"register_report_sales": true, "register_reports": true,
	"returned_payments": true, "sale_reversal_items": true, "sale_reversal_tenders": true, "sale_reversals": true,
	"staff": true, "stock_receipts": true, "supplier_bills": true,
	"workspace_target_changes": true, "workspace_targets": true,
}

// planTables hold what the business pays AumKeeper, which is always in US
// dollars (#1343).
var planTables = map[string]bool{"plan_orders": true, "plan_payments": true, "subscription": true}

// HasCurrencyColumn reports whether the export file name ends with a
// currency column.
func HasCurrencyColumn(name string) bool { return moneyTables[name] || planTables[name] }

// currencyOf is what the currency column of the file name says, or "" for a
// file without one.
func (e *Writer) currencyOf(name string) string {
	switch {
	case moneyTables[name]:
		return e.code
	case planTables[name]:
		return currency.DefaultCode
	}
	return ""
}
