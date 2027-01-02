package repository

import (
	"strings"

	"aumkeeper/internal/export"
)

// What a business's data export (#62) holds, table by table. Every table
// with a business's data is either read by exportQueries or listed in
// exportOmitted with the reason; TestEveryBusinessTableIsExportedOrOmitted
// fails on one that is in neither. This file has no database code.

// exportQuery reads one CSV file for one workspace ($1). Every column is
// cast to text so the CSV shows exactly what's stored; "expression AS name"
// names a computed column. The first table after FROM is the one the file
// covers. Staff SSNs are never exported, not even the last four digits.
type exportQuery struct {
	name    string
	columns []string
	from    string // FROM ... WHERE ..., using $1 for the workspace
	order   string
	need    exportNeed // who gets the file
	pay     []string   // columns only for people who may see pay
}

// exportNeed is the extra permission a file needs beyond exporting.
type exportNeed int

const (
	anyone    exportNeed = iota // everyone who may export
	payroll                     // may see payroll (export.Access.Payroll)
	ownerOnly                   // the owner (export.Access.Owner)
)

// statement returns the query and CSV header for what access allows, or
// false when the file is left out. The zero Access gets the least.
func (q exportQuery) statement(access export.Access) (sql string, header []string, ok bool) {
	if q.need == payroll && !access.Payroll || q.need == ownerOnly && !access.Owner {
		return "", nil, false
	}
	columns := append([]string(nil), q.columns...)
	if access.Payroll {
		columns = append(columns, q.pay...)
	}
	selects := make([]string, len(columns))
	header = make([]string, len(columns))
	for i, c := range columns {
		if at := strings.LastIndex(c, " AS "); at >= 0 {
			header[i] = c[at+4:]
			selects[i] = "(" + c[:at] + ")::text AS " + header[i]
			continue
		}
		header[i] = c[strings.LastIndex(c, ".")+1:]
		selects[i] = c + "::text"
	}
	return "SELECT " + strings.Join(selects, ", ") + " " + q.from + " ORDER BY " + q.order, header, true
}

// exportOmitted names every business table left out of the export, and why.
var exportOmitted = map[string]string{
	// Sign-in and security material.
	"ownership_claims":          "hand-over links made by AumKeeper staff (token hashes)",
	"owner_questionnaires":      "a private link made by AumKeeper staff (token hash); its answers are in owner_questionnaire_answers",
	"pickup_status_links":       "private order-status links (token digests)",
	"store_devices":             "which devices are signed in for store PIN use (token hashes)",
	"store_sessions":            "sign-in sessions",
	"sessions":                  "sign-in sessions",
	"shopify_connections":       "an encrypted provider token; unused",
	"stripe_checkout_attempts":  "payment provider identifiers",
	"shopify_product_snapshots": "provider copy with provider identifiers; unused",

	// Aum: conversations, its working records and access logs.
	"assistant_drafts":          "Aum drafts",
	"aum_access_events":         "internal AI access log",
	"aum_access_grants":         "internal AI access log",
	"aum_conversations":         "Aum conversations",
	"aum_conversation_messages": "Aum conversations",
	"aum_execution_events":      "internal AI run log",
	"aum_executions":            "internal AI run log",
	"aum_incidents":             "AumKeeper's own list of problems to fix, codes and counts only",
	"aum_memories":              "Aum memory",
	"aum_objective_events":      "internal AI run log",
	"aum_objective_schedules":   "Aum working records",
	"aum_objective_tasks":       "Aum working records",
	"aum_objectives":            "Aum working records",
	"aum_refusals":              "internal AI access log",
	"aum_session_notices":       "Aum notices",
	"ai_spend_events":           "AumKeeper's own AI cost log",
	"ai_spend_limits":           "AumKeeper's own AI cost limit",
	"delegation_decisions":      "Aum spending limits, not switched on in the app",
	"delegation_policies":       "Aum spending limits, not switched on in the app",
	"delegation_settings":       "Aum spending limits, not switched on in the app",
	"delegation_spend":          "Aum spending limits, not switched on in the app",

	// Photos and files.
	"customer_photos":               "photos",
	"owner_questionnaire_files":     "photos and menus the owner sent",
	"product_images":                "photos",
	"routine_photos":                "photos",
	"staff_photos":                  "photos",
	"storefront_brand_images":       "pictures",
	"storefront_studio_hero_images": "pictures",

	// AumKeeper's own bookkeeping and each person's own settings.
	"admin_removal_audit":      "log of AumKeeper staff's removal reviews (#1120)",
	"routine_reports":          "a marker that stops one report from being sent twice",
	"routine_move_batches":     "when suggested routine times were applied, kept to undo them; the times are in routines",
	"routine_moves":            "the routine times before and after a suggestion was applied, kept to undo it",
	"cash_drawer_ledger_days":  "a marker of which drawer days are already in the journals",
	"digest_prefs":             "each person's own email choices",
	"digest_sends":             "log of AumKeeper's summary emails",
	"entitlement_grants":       "AumKeeper's free-period bookkeeping, with email hashes",
	"feedback":                 "messages people sent to AumKeeper's team, with browser details",
	"first_sale_tour":          "each person's progress through the welcome tour",
	"growth_conversion_events": "AumKeeper's product analytics",
	"pricing_notices":          "log of AumKeeper's pricing emails",
	"prospect_audit":           "log of AumKeeper staff actions",
	"storefront_slug_claims":   "reservation of web addresses; the current one is in online_store",
	"trial_emails":             "log of AumKeeper's trial emails",
	"workspace_deletions":      "AumKeeper's record that a business was deleted",
}

type extraColumn struct{ column, usual string }

// exportExtras are more last columns for a file, each left out while every
// row holds its usual value, so the file of a business that doesn't use them
// stays as it was. orders.tax_inclusive: the tax is inside the total, not
// added. orders.tax_removed: how much of the discount is tax taken out of
// the price of a sale with no tax.
var exportExtras = map[string][]extraColumn{
	"orders":   {{"tax_inclusive", "false"}, {"tax_removed", "0.00"}},
	"invoices": {{"seller_tax_number", ""}},
}

// categoryColumns are more last columns for a business that has made a tax
// category (#1536): the category of each product, and how each line and
// return was taxed.
var categoryColumns = map[string][]string{
	"products":            {"(SELECT c.name FROM tax_categories c WHERE c.workspace_id = products.workspace_id AND c.id = tax_category_id) AS tax_category"},
	"order_items":         {"i.tax_category", "i.tax_kind", "i.tax_rate", "i.net_cents", "i.tax_cents"},
	"sale_reversal_items": {"i.net_cents", "i.tax_cents"},
}

// withExtra returns q with its extra column.
func (q exportQuery) withExtra(column string) exportQuery {
	q.columns = append(q.columns[:len(q.columns):len(q.columns)], column)
	return q
}

// ExportFile is one file of the export: the table it covers and the columns
// someone with every permission gets.
type ExportFile struct {
	Name, Table string
	Columns     []string
}

// ExportFiles lists the export's files, for the currency guard test.
func ExportFiles() []ExportFile {
	out := make([]ExportFile, len(exportQueries))
	for i, q := range exportQueries {
		for _, extra := range exportExtras[q.name] {
			q = q.withExtra(extra.column)
		}
		for _, column := range categoryColumns[q.name] {
			q = q.withExtra(column)
		}
		_, header, _ := q.statement(export.Access{Payroll: true, Owner: true})
		out[i] = ExportFile{Name: q.name, Table: strings.Fields(q.from)[1], Columns: header}
	}
	return out
}

// ExportCoverage returns the tables the export reads and the ones it leaves
// out with reasons, for the schema guard test.
func ExportCoverage() (exported map[string]bool, omitted map[string]string) {
	exported = map[string]bool{}
	for _, q := range exportQueries {
		exported[strings.Fields(q.from)[1]] = true
	}
	return exported, exportOmitted
}

var exportQueries = []exportQuery{
	{"owner_questionnaire_answers", []string{"a.question", "a.known", "a.state", "a.answer", "a.answered_at", "a.applied_at", "q.submitted_at", "q.submitted_name", "q.consent_text"},
		"FROM owner_questionnaire_answers a JOIN owner_questionnaires q ON q.id = a.questionnaire_id WHERE q.workspace_id = $1", "a.question", ownerOnly, nil},
	{"customers", []string{"id", "first_name", "last_name", "company", "email", "phone_number", "street_address", "city", "state", "zip_code", "price_level", "is_walk_in", "status", "notes", "created_at"},
		"FROM customers WHERE workspace_id = $1", "id", anyone, nil},
	{"products", []string{"id", "sku", "name", "brand", "category", "description", "unit", "price", "wholesale_price", "cost", "stock_quantity", "reorder_level", "status", "created_at", "family_id", "variant", "manufacturer", "part_number", "attributes", "min_age", "online_published", "online_price", "online_pickup", "online_delivery", "online_shipping", "online_inquiry", "NOT track_stock AS made_to_order", "sold_out", "prep_minutes"},
		"FROM products WHERE workspace_id = $1", "id", anyone, nil},
	// Bulk edits: who changed what, and each record's value before and after.
	{"list_imports", []string{"id", "kind", "user_email", "undone_by_email", "created_at", "undone_at"},
		"FROM list_imports WHERE workspace_id = $1", "id", anyone, nil},
	{"list_import_records", []string{"list_import_id", "record_id", "state"},
		"FROM list_import_records WHERE workspace_id = $1", "list_import_id, record_id", anyone, nil},
	{"bulk_edits", []string{"id", "kind", "field", "action", "find_text", "new_value", "status", "selected", "too_long", "user_email", "undone_by_email", "created_at", "applied_at", "undone_at"},
		"FROM bulk_edits WHERE workspace_id = $1", "id", anyone, nil},
	{"bulk_edit_changes", []string{"bulk_edit_id", "record_id", "before_value", "after_value", "state"},
		"FROM bulk_edit_changes WHERE workspace_id = $1", "bulk_edit_id, record_id", anyone, nil},
	// What each product import did. The uploaded file itself isn't kept.
	{"product_imports", []string{"id", "file_name", "status", "total_rows", "created", "updated", "skipped", "failed", "removed", "restored", "user_email", "created_at", "started_at", "finished_at"},
		"FROM product_imports WHERE workspace_id = $1", "id", anyone, nil},
	{"product_import_rows", []string{"import_id", "line", "name", "sku", "outcome", "reason", "product_id", "change"},
		"FROM product_import_rows WHERE workspace_id = $1", "import_id, position", anyone, nil},
	// Left out while the business has none: see ExportWorkspace.
	{"tax_categories", []string{"id", "name", "kind", "rate", "active", "created_at", "updated_at"},
		"FROM tax_categories WHERE workspace_id = $1", "id", anyone, nil},
	{"orders", []string{"id", "number", "customer_id", "order_date", "status", "subtotal", "discount", "tax_rate", "tax", "total", "notes", "channel", "service", "created_at"},
		"FROM orders WHERE workspace_id = $1", "id", anyone, nil},
	{"order_items", []string{"i.id", "i.order_id", "i.product_id", "i.sku", "i.name", "i.quantity", "i.unit_price", "i.discount", "i.line_total", "i.price_note", "i.unit_cost_snapshot", "i.pack_units", "i.pack_id", "i.ingredient_cost_cents", "i.ingredient_estimate_cents", "NOT i.stock_tracked AS made_to_order"},
		"FROM order_items i JOIN orders o ON o.id = i.order_id WHERE o.workspace_id = $1", "i.id", anyone, nil},
	{"dish_ingredients", []string{"dish_id", "ingredient_id", "units", "updated_at"},
		"FROM dish_ingredients WHERE workspace_id = $1", "dish_id, ingredient_id", anyone, nil},
	{"order_item_ingredients", []string{"item_id", "product_id", "name", "units", "units_taken", "unit_cost_cents"},
		"FROM order_item_ingredients WHERE workspace_id = $1", "item_id, product_id", anyone, nil},
	// Drafts and past orders from another system. They are not sales here.
	{"imported_orders", []string{"id", "kind", "state", "source", "number", "order_date", "source_status", "invoice_sent", "payment_status", "fulfillment_status", "customer_id", "customer_name", "customer_company", "customer_email", "customer_phone", "discount_cents", "shipping_cents", "tax_cents", "tax_inclusive", "total_cents", "notes", "order_id", "created_at", "closed_at"},
		"FROM imported_orders WHERE workspace_id = $1", "id", anyone, nil},
	{"imported_order_lines", []string{"id", "imported_order_id", "position", "product_id", "name", "sku", "barcode", "quantity", "unit_price_cents", "discount_cents", "not_taxable"},
		"FROM imported_order_lines WHERE workspace_id = $1", "imported_order_id, position", anyone, nil},
	{"sale_reversals", []string{"r.id", "r.order_id", "r.kind", "r.reversal_date", "r.reason", "r.actor_email", "r.net_cents", "r.tax_cents", "r.created_at"},
		"FROM sale_reversals r JOIN orders o ON o.id = r.order_id WHERE o.workspace_id = $1", "r.id", anyone, nil},
	{"sale_reversal_items", []string{"i.reversal_id", "i.item_id", "i.quantity", "i.restocked", "i.cost_cents"},
		"FROM sale_reversal_items i JOIN sale_reversals r ON r.id = i.reversal_id JOIN orders o ON o.id = r.order_id WHERE o.workspace_id = $1", "i.reversal_id, i.item_id", anyone, nil},
	{"sale_reversal_tenders", []string{"t.reversal_id", "t.payment_id", "t.method", "t.amount_cents"},
		"FROM sale_reversal_tenders t JOIN sale_reversals r ON r.id = t.reversal_id JOIN orders o ON o.id = r.order_id WHERE o.workspace_id = $1", "t.reversal_id, t.payment_id", anyone, nil},
	{"cash_drawer_days", []string{"business_date", "opening_cents", "opened_at", "opened_by", "closed_at", "closed_by", "close_record"},
		"FROM cash_drawer_days WHERE workspace_id = $1", "business_date", anyone, nil},
	{"cash_drawer_movements", []string{"id", "business_date", "kind", "cents", "reason", "recorded_at", "recorded_by"},
		"FROM cash_drawer_movements WHERE workspace_id = $1", "id", anyone, nil},
	{"invoices", []string{"id", "number", "order_id", "issue_date", "due_date", "amount", "amount_paid", "status", "paid_on", "created_at"},
		"FROM invoices WHERE workspace_id = $1", "id", anyone, nil},
	{"invoice_payments", []string{"id", "invoice_id", "paid_on", "amount", "method", "reference", "note", "recorded_by_email", "created_at"},
		"FROM invoice_payments WHERE workspace_id = $1", "id", anyone, nil},
	{"returned_payments", []string{"id", "invoice_id", "payment_id", "method", "cents", "paid_on", "returned_on", "created_at"},
		"FROM invoice_payment_returns WHERE workspace_id = $1", "id", anyone, nil},
	// Quote requests from the online store. The form token stays out.
	{"quote_requests", []string{"id", "product_id", "product_name", "name", "email", "phone", "message", "status", "created_at", "updated_at"},
		"FROM service_inquiries WHERE workspace_id = $1", "id", anyone, nil},
	{"income_and_expenses", []string{"id", "entry_date", "kind", "category", "description", "amount", "created_at"},
		"FROM ledger_entries WHERE workspace_id = $1", "id", anyone, nil},
	{"food_cost_methods", []string{"id", "method", "cost_code", "pay_code", "accountant", "starts_on", "set_by", "created_at"},
		"FROM food_cost_methods WHERE workspace_id = $1", "id", anyone, nil},
	{"suppliers", []string{"id", "name", "kind", "contact_name", "email", "phone", "address", "website", "account_number", "terms", "lead_time_days", "notes", "archived_at", "created_at"},
		"FROM suppliers WHERE workspace_id = $1", "id", anyone, nil},
	// The form key stays out.
	{"supplier_contacts", []string{"id", "supplier_id", "name", "role", "phone", "email", "notes", "created_at"},
		"FROM supplier_contacts WHERE workspace_id = $1", "supplier_contacts.id", anyone, nil},
	{"purchase_orders", []string{"id", "number", "supplier_id", "status", "expected_on", "note", "approved_at", "sent_at", "cancelled_at", "created_at", "updated_at"},
		"FROM purchase_orders WHERE workspace_id = $1", "id", anyone, nil},
	{"purchase_order_items", []string{"id", "po_id", "product_id", "ordered_units", "unit_cost_cents", "received_units", "cancelled_units", "pack_units"},
		"FROM purchase_order_lines WHERE workspace_id = $1", "po_id, id", anyone, nil},
	{"staff", []string{"id", "employee_code", "first_name", "middle_name", "last_name", "job_role", "email", "phone_number", "street_address", "city", "state", "zip_code", "status", "notes", "created_at"},
		"FROM staff WHERE workspace_id = $1", "id", anyone, []string{"wage", "payment_frequency", "tax_file_status", "dependents_claimed"}},
	{"time_entries", []string{"t.id", "t.staff_id", "t.clock_in", "t.clock_out", "t.reviewed_at"},
		"FROM time_entries t JOIN staff s ON s.id = t.staff_id WHERE s.workspace_id = $1", "t.id", anyone, nil},
	{"task_projects", []string{"id", "title", "target"},
		"FROM task_projects WHERE workspace_id = $1", "id", anyone, nil},
	{"task_milestones", []string{"id", "project_id", "title", "due"},
		"FROM task_milestones WHERE workspace_id = $1", "id", anyone, nil},
	{"tasks", []string{"id", "staff_id", "title", "notes", "kind", "priority", "status", "due_date", "created_at", "completed_at", "cancelled_at", "cancel_reason", "plan_id", "repeat", "needs_check", "submitted_at", "checked_at", "check_note", "pickup_order_id", "milestone_id", "repeat_day"},
		"FROM tasks WHERE workspace_id = $1", "id", anyone, nil},
	{"task_issues", []string{"i.id", "i.task_id", "i.title", "i.resolved"},
		"FROM task_issues i JOIN tasks t ON t.id = i.task_id WHERE t.workspace_id = $1", "i.task_id, i.id", anyone, nil},
	{"task_comments", []string{"c.id", "c.task_id", "c.author", "c.body", "c.created_at"},
		"FROM task_comments c JOIN tasks t ON t.id = c.task_id WHERE t.workspace_id = $1", "c.task_id, c.id", anyone, nil},
	{"routines", []string{"id", "title", "category", "department", "role", "staff_id", "location", "priority", "cadence", "due_minutes", "steps", "proof", "approval", "basis", "source", "status", "approved_at", "created_at"},
		"FROM routines WHERE workspace_id = $1", "id", anyone, nil},
	{"routine_rounds", []string{"id", "routine_id", "occurs_at", "due_at", "title", "location", "priority", "report", "status", "readings", "out_of_range", "note", "done_by_staff", "done_by_name", "done_at", "checked_by_name", "checked_at", "check_note", "task_id"},
		"FROM routine_rounds WHERE workspace_id = $1", "id", anyone, nil},
	{"routine_settings", []string{"shift_starts", "kitchen_from", "kitchen_to", "cook_until", "jurisdictions", "features", "package"},
		"FROM routine_settings WHERE workspace_id = $1", "workspace_id", anyone, nil},
	{"customer_documents", []string{"d.id", "d.customer_id", "d.kind", "d.title", "d.number", "d.issuing_state", "d.expires_on", "d.file_name", "d.source", "d.verified_at", "d.created_at"},
		"FROM customer_documents d WHERE d.workspace_id = $1", "d.customer_id, d.id", anyone, nil},
	{"checklists", []string{"id", "name", "position", "archived", "created_at"},
		"FROM checklists WHERE workspace_id = $1", "id", anyone, nil},
	{"checklist_items", []string{"i.id", "i.checklist_id", "i.title", "i.position", "i.archived"},
		"FROM checklist_items i JOIN checklists c ON c.id = i.checklist_id WHERE c.workspace_id = $1", "i.checklist_id, i.id", anyone, nil},
	{"checklist_ticks", []string{"t.item_id", "t.day", "t.done_by_name", "t.done_at"},
		"FROM checklist_ticks t JOIN checklist_items i ON i.id = t.item_id JOIN checklists c ON c.id = i.checklist_id WHERE c.workspace_id = $1", "t.day, t.item_id", anyone, nil},
	{"launch_guides", []string{"id", "start_date", "outcome", "decision", "decision_note", "reviewed_at", "review_task_id", "created_at"},
		"FROM launch_guides WHERE workspace_id = $1", "id", anyone, nil},
	{"launch_guide_steps", []string{"guide_id", "day", "task_id"},
		"FROM launch_guide_steps WHERE workspace_id = $1", "guide_id, day", anyone, nil},
	{"pricing_checks", []string{"id", "created_email", "created_at", "label", "price_cents", "unit_cost_cents", "fixed_cents", "units", "costs_verified_at", "costs_note", "test_price_cents", "compared_at", "decision", "decision_note", "decided_at", "plan_price_cents", "plan_updated_at"},
		"FROM pricing_checks WHERE workspace_id = $1", "id", anyone, nil},
	{"support_cases", []string{"id", "customer_id", "customer_name", "order_id", "kind", "subject", "details", "status", "assigned_to", "due_date", "resolution", "resolved_at", "reopened_count", "reopened_at", "opened_by", "created_at", "updated_at"},
		"FROM support_cases WHERE workspace_id = $1", "id", anyone, nil},
	{"support_case_events", []string{"id", "case_id", "kind", "body", "actor_id", "actor_name", "created_at"},
		"FROM support_case_events WHERE workspace_id = $1", "id", anyone, nil},
	{"workspace_targets", []string{"id", "measure", "baseline_cents", "target_cents", "budget_cents", "period_start", "period_end", "owner_user_id", "status", "approved_by", "approved_at", "created_by", "created_at", "updated_at"},
		"FROM workspace_targets WHERE workspace_id = $1", "id", anyone, nil},
	{"workspace_target_changes", []string{"id", "target_id", "action", "changed_by", "old_target_cents", "new_target_cents", "old_budget_cents", "new_budget_cents", "reason", "created_at"},
		"FROM workspace_target_changes WHERE workspace_id = $1", "id", anyone, nil},
	{"ratings", []string{"id", "kind", "task_id", "staff_id", "staff_name", "task_title", "completion", "quality", "timeliness", "consistency", "training", "overall", "on_time", "comment", "reviewer_name", "rated_on", "reviewed_at"},
		"FROM task_reviews WHERE workspace_id = $1", "id", anyone, nil},

	// The business itself and who is on its team.
	{"business", []string{"name", "industry", "team_size", "state", "sales_tax_rate", "invoice_reminders", "require_two_factor", "time_zone", "created_at", "country", "currency"},
		"FROM workspaces WHERE id = $1", "name", anyone, nil},
	{"business_settings", []string{"w.country", "w.time_zone", "w.tax_name", "w.tax_number", "w.sales_tax_rate", "w.prices_include_tax",
		"f.tax_registration", "f.no_tax_price", "f.purchase_tax", "f.year_start_month", "f.year_start_day", "f.confirmed_at", "f.confirmed_label", "w.currency"},
		"FROM business_finance_settings f JOIN workspaces w ON w.id = f.workspace_id WHERE f.workspace_id = $1", "w.id", anyone, nil},
	{"business_settings_changes", []string{"id", "changed_at", "actor_label", "actor_role", "field", "old_value", "new_value"},
		"FROM business_finance_changes WHERE workspace_id = $1", "id", anyone, nil},
	{"team_members", []string{"u.email", "u.full_name", "m.role", "m.created_at"},
		"FROM workspace_members m JOIN users u ON u.id = m.user_id WHERE m.workspace_id = $1", "u.email", anyone, nil},
	{"invitations", []string{"id", "email", "role", "created_at", "expires_at", "accepted_at"},
		"FROM invitations WHERE workspace_id = $1", "invitations.id", anyone, nil},
	{"subscription", []string{"status", "plan", "locations", "billing_interval", "unit_price_cents", "payment_method", "trial_ends_at", "paid_through", "created_at"},
		"FROM subscriptions WHERE workspace_id = $1", "created_at", anyone, nil},
	{"plan_orders", []string{"id", "plan", "locations", "billing_interval", "unit_price_cents", "start_fee_cents", "months_paid", "weeks_paid", "launch_offer", "status", "contact_name", "contact_phone", "notes", "created_by_email", "created_at", "activated_at"},
		"FROM plan_orders WHERE workspace_id = $1", "plan_orders.id", anyone, nil},
	// The form key stays out.
	{"plan_payments", []string{"id", "order_id", "kind", "amount_cents", "method", "reference", "recorded_at"},
		"FROM plan_payments WHERE workspace_id = $1", "plan_payments.id", anyone, nil},

	// Work given to Aum Influencers (#1212, #1213). The one-time form key
	// and the access grant's number stay out.
	{"influencer_assignments", []string{"id", "invited_email", "title", "scope", "deliverables", "tools", "ends_on", "status", "terms_version", "created_at", "accepted_at", "declined_at", "ended_at",
		// The business is not told that someone withdrew their registration;
		// the page says the influencer ended it.
		"CASE ended_by WHEN 'withdrawal' THEN 'influencer' ELSE ended_by END AS ended_by"},
		"FROM influencer_assignments WHERE workspace_id = $1", "influencer_assignments.id", anyone, nil},
	{"influencer_contributions", []string{"assignment_id", "seq", "kind", "deliverable", "note", "rating", "side", "recorded_at", "prev_hash", "hash"},
		"FROM influencer_contributions WHERE workspace_id = $1", "influencer_contributions.assignment_id, influencer_contributions.seq", anyone, nil},

	// Catalog, stock and purchasing.
	{"product_families", []string{"id", "name"},
		"FROM product_families WHERE workspace_id = $1", "product_families.id", anyone, nil},
	{"product_packs", []string{"id", "product_id", "name", "units", "price", "wholesale_price", "active", "created_at", "updated_at"},
		"FROM product_packs WHERE workspace_id = $1", "product_packs.id", anyone, nil},
	{"price_tiers", []string{"id", "product_id", "pack_id", "min_qty", "price"},
		"FROM price_tiers WHERE workspace_id = $1", "price_tiers.id", anyone, nil},
	{"product_codes", []string{"id", "product_id", "pack_id", "kind", "code", "created_at"},
		"FROM product_codes WHERE workspace_id = $1", "product_codes.id", anyone, nil},
	{"product_history", []string{"id", "product_id", "summary", "user_email", "created_at"},
		"FROM product_events WHERE workspace_id = $1", "product_events.id", anyone, nil},
	{"stock_locations", []string{"id", "name"},
		"FROM stock_locations WHERE workspace_id = $1", "stock_locations.id", anyone, nil},
	{"location_stock", []string{"location_id", "product_id", "quantity"},
		"FROM location_stock WHERE workspace_id = $1", "location_id, product_id", anyone, nil},
	{"stock_movements", []string{"id", "product_id", "change", "balance", "reason", "note", "order_id", "user_email", "created_at"},
		"FROM stock_movements WHERE workspace_id = $1", "stock_movements.id", anyone, nil},
	{"stock_receipts", []string{"id", "product_id", "movement_id", "po_line_id", "pack_id", "pack_name", "pack_units", "packs", "units", "pack_cost", "unit_cost", "cost_before", "cost_after", "stock_before", "vendor_ref", "note", "user_email", "created_at"},
		"FROM stock_receipts WHERE workspace_id = $1", "stock_receipts.id", anyone, nil},
	{"stock_counts", []string{"id", "status", "note", "created_email", "created_at", "posted_email", "posted_at", "kind", "source", "left_out", "undoes", "joined_into"},
		"FROM stock_counts WHERE workspace_id = $1", "stock_counts.id", anyone, nil},
	{"stock_count_lines", []string{"l.count_id", "l.product_id", "l.expected", "l.counted", "l.counted_at", "l.applied_change", "l.movement_id", "l.unsure"},
		"FROM stock_count_lines l JOIN stock_counts c ON c.id = l.count_id WHERE c.workspace_id = $1", "l.count_id, l.product_id", anyone, nil},
	{"stock_count_areas", []string{"a.id", "a.count_id", "a.name", "a.counted_by", "a.counted_at"},
		"FROM stock_count_areas a JOIN stock_counts c ON c.id = a.count_id WHERE c.workspace_id = $1", "a.id", anyone, nil},
	{"stock_count_area_lines", []string{"al.area_id", "al.product_id", "al.expected", "al.counted", "al.counted_at", "al.unsure"},
		"FROM stock_count_area_lines al JOIN stock_count_areas a ON a.id = al.area_id JOIN stock_counts c ON c.id = a.count_id WHERE c.workspace_id = $1", "al.area_id, al.product_id", anyone, nil},
	{"supplier_bills", []string{"b.id", "b.po_id", "b.supplier_id", "b.invoice_ref", "b.cents", "b.billed_on", "b.ahead_cents", "b.ahead_reason", "b.created_at", "(SELECT j.id FROM accounting_journals j WHERE j.workspace_id = b.workspace_id AND j.source_key = 'receipt:' || b.bill_key) AS journal_id", "b.tax_cents", "b.tax_treatment"},
		"FROM purchase_order_bills b WHERE b.workspace_id = $1", "b.id", anyone, nil},

	// Reports of another register that the owner kept (#1677).
	{"register_reports", []string{"id", "register", "kind", "file_name", "first_day", "last_day", "through_day", "by_day", "row_count", "skipped_count", "net_cents", "tax_cents", "stated_cents", "includes_tax", "unsure", "before_discounts", "tax_unclear", "array_to_string(cautions, ' ') AS warnings", "created_email", "created_at"},
		"FROM pos_imports WHERE workspace_id = $1", "pos_imports.id", anyone, nil},
	{"register_report_sales", []string{"import_id AS report_id", "position", "day", "code", "name", "category", "row_count", "quantity_milli", "net_cents", "tax_cents", "cost_cents"},
		"FROM pos_import_facts WHERE workspace_id = $1", "import_id, pos_import_facts.position", anyone, nil},
	{"register_report_days", []string{"register_key AS register", "day", "import_id AS report_id"},
		"FROM pos_import_days WHERE workspace_id = $1", "register_key, pos_import_days.day", anyone, nil},

	// Customers, sales and service.
	{"customer_consent", []string{"customer_id", "channel", "status", "source", "granted_at", "withdrawn_at", "updated_at"},
		"FROM customer_contact_consent WHERE workspace_id = $1", "customer_id, channel", anyone, nil},
	{"customer_document_requests", []string{"id", "customer_id", "kinds", "message", "expires_at", "created_at", "cancelled_at", "last_upload_at"},
		"FROM customer_document_requests WHERE workspace_id = $1", "customer_document_requests.id", anyone, nil},
	{"customer_merges", []string{"id", "kept_customer_id", "merged_customer_id", "merged_name", "merged_email", "merged_phone", "orders_moved", "documents_moved", "merged_at"},
		"FROM customer_merges WHERE workspace_id = $1", "customer_merges.id", anyone, nil},
	{"parked_sales", []string{"id", "label", "items", "payload", "status", "created_at", "expires_at", "closed_at"},
		"FROM parked_sales WHERE workspace_id = $1", "parked_sales.id", anyone, nil},
	{"invoice_emails", []string{"id", "invoice_id", "kind", "to_email", "sent_by", "sent_at"},
		"FROM invoice_emails WHERE workspace_id = $1", "invoice_emails.id", anyone, nil},
	{"pickup_orders", []string{"p.order_id", "p.checkout_email", "p.stage", "p.accepted_at", "p.estimate_at", "p.preparing_at", "p.ready_at", "p.collected_at", "p.declined_at", "p.decline_reason", "p.expired_by_system_at", "p.unpaid_handoff_cents", "p.unpaid_reason", "p.notice_attempted_at", "p.notice_result", "p.pickup_details"},
		"FROM pickup_workflows p JOIN orders o ON o.id = p.order_id WHERE o.workspace_id = $1", "p.order_id", anyone, nil},
	{"pickup_times_chosen", []string{"order_id", "slot_start", "slot_end"},
		"FROM pickup_order_slots WHERE workspace_id = $1", "order_id", anyone, nil},
	{"pickup_order_rules", []string{"order_id", "accept_hours", "hold_booked", "collect_days", "policy_note"},
		"FROM pickup_order_rules WHERE workspace_id = $1", "order_id", anyone, nil},
	{"pickup_steps", []string{"id", "order_id", "action", "from_stage", "to_stage", "reason", "estimate_at", "unpaid_cents", "actor_label", "recorded_at"},
		"FROM pickup_events WHERE workspace_id = $1", "pickup_events.id", anyone, nil},
	// A message is about an order or, for a quote alert, a quote request
	// (inquiry_id is quote_requests.id).
	{"pickup_messages", []string{"id", "order_id", "inquiry_id", "event", "channel", "recipient", "status", "attempts", "accepted_at", "resent_at", "created_at"},
		"FROM pickup_notifications WHERE workspace_id = $1", "pickup_notifications.id", anyone, nil},

	// The online store and its settings.
	{"online_store", []string{"slug", "display_name", "description", "contact_email", "enabled", "public_phone", "pickup_address", "arrival_instructions", "legacy_pickup", "pickup_paused", "pickup_prep_minutes", "pickup_cutoff_minutes", "age_gate", "theme", "updated_at"},
		"FROM storefronts WHERE workspace_id = $1", "slug", anyone, nil},
	{"online_store_pickup_hours", []string{"weekday", "opens_minute", "closes_minute"},
		"FROM storefront_pickup_hours WHERE workspace_id = $1", "storefront_pickup_hours.weekday, storefront_pickup_hours.opens_minute", anyone, nil},
	{"online_store_closed_days", []string{"day", "note"},
		"FROM storefront_pickup_closures WHERE workspace_id = $1", "day", anyone, nil},
	{"online_store_pickup_slots", []string{"slot_minutes", "capacity"},
		"FROM storefront_pickup_slots WHERE workspace_id = $1", "slot_minutes", anyone, nil},
	{"online_store_pickup_rules", []string{"accept_hours", "hold_booked", "collect_days", "policy_note"},
		"FROM storefront_pickup_rules WHERE workspace_id = $1", "accept_hours", anyone, nil},
	{"online_store_design_draft", []string{"theme", "updated_at"},
		"FROM storefront_studio_drafts WHERE workspace_id = $1", "updated_at", anyone, nil},
	{"online_store_design_versions", []string{"version", "theme", "source", "restored_from", "published_at"},
		"FROM storefront_versions WHERE workspace_id = $1", "storefront_versions.version", anyone, nil},
	{"online_store_domains", []string{"hostname", "status", "activated_at", "created_at"},
		"FROM storefront_domains WHERE workspace_id = $1", "storefront_domains.id", anyone, nil},

	// Schedules, staff notes and work files.
	{"shifts", []string{"id", "staff_id", "starts_at", "ends_at", "position", "notes", "published_at", "created_at", "updated_at"},
		"FROM shifts WHERE workspace_id = $1", "shifts.id", anyone, nil},
	{"schedule_publications", []string{"id", "week_start", "published_at", "actor_email", "shift_count", "acknowledged"},
		"FROM schedule_publications WHERE workspace_id = $1", "schedule_publications.id", anyone, nil},
	{"time_entry_changes", []string{"id", "entry_id", "kind", "old_clock_in", "old_clock_out", "new_clock_in", "new_clock_out", "reason", "actor_email", "created_at"},
		"FROM time_entry_changes WHERE workspace_id = $1", "time_entry_changes.id", anyone, nil},
	{"improvement_plans", []string{"id", "staff_id", "notes", "status", "outcome", "baseline_rating", "baseline_reviews", "created_by_name", "created_at", "closed_at"},
		"FROM improvement_plans WHERE workspace_id = $1", "improvement_plans.id", anyone, nil},
	{"improvement_plan_resources", []string{"id", "plan_id", "kind", "title", "url", "created_at"},
		"FROM plan_resources WHERE workspace_id = $1", "plan_resources.id", anyone, nil},
	{"staff_feedback", []string{"id", "staff_id", "author_name", "body", "created_at"},
		"FROM staff_feedback WHERE workspace_id = $1", "staff_feedback.id", anyone, nil},
	{"checklist_handoffs", []string{"id", "item_id", "day", "checklist_name", "item_title", "note", "created_by_name", "created_at", "resolved_by_name", "resolved_at"},
		"FROM checklist_handoffs WHERE workspace_id = $1", "checklist_handoffs.id", anyone, nil},
	{"task_attachments", []string{"id", "task_id", "kind", "title", "url", "created_at"},
		"FROM task_media WHERE workspace_id = $1", "task_media.id", anyone, nil},
	{"business_plans", []string{"id", "title", "proposed_tasks", "status", "approved_at", "executed_at", "created_at"},
		"FROM startup_plans WHERE workspace_id = $1", "startup_plans.id", anyone, nil},

	// Payroll: only for people who may open the payroll page.
	{"payroll_runs", []string{"id", "period_start", "period_end", "status", "paid_on", "total_gross", "created_at", "updated_at"},
		"FROM payroll_runs WHERE workspace_id = $1", "payroll_runs.id", payroll, nil},
	{"payroll_lines", []string{"l.id", "l.run_id", "l.staff_id", "l.name", "l.pay_type", "l.rate", "l.regular_hours", "l.overtime_hours", "l.gross", "l.note"},
		"FROM payroll_lines l JOIN payroll_runs r ON r.id = l.run_id WHERE r.workspace_id = $1", "l.id", payroll, nil},

	// Accounting. Some posting keys end in a one-time form key, which is
	// cut off here.
	{"accounting_accounts", []string{"id", "code", "name", "account_group", "normal_side", "active", "parent_id", "archived_at"},
		"FROM accounting_accounts WHERE workspace_id = $1", "accounting_accounts.id", anyone, nil},
	{"accounting_journals", []string{"id", "entry_date", "CASE WHEN source_key ~ '^(receipt|bill-paid|vendor-payment|vendor-payment-reversal|vendor-credit):' THEN split_part(source_key, ':', 1) ELSE source_key END AS source", "regexp_replace(description, ' po-pay-[A-Za-z0-9_-]+', '', 'g') AS description", "posted", "reverses_journal_id", "created_at"},
		"FROM accounting_journals WHERE workspace_id = $1", "accounting_journals.id", anyone, nil},
	{"accounting_lines", []string{"id", "journal_id", "account_id", "debit_cents", "credit_cents"},
		"FROM accounting_lines WHERE workspace_id = $1", "accounting_lines.id", anyone, nil},
	{"accounting_bill_allocations", []string{"id", "bill_journal_id", "journal_id", "kind", "cents", "created_at"},
		"FROM accounting_bill_allocations WHERE workspace_id = $1", "accounting_bill_allocations.id", anyone, nil},
	{"accounting_opening_balances", []string{"opening_date", "balances", "status", "journal_id", "updated_at"},
		"FROM accounting_opening_drafts WHERE workspace_id = $1", "opening_date", anyone, nil},
	{"card_settlements", []string{"id", "provider", "reference", "settled_on", "gross_cents", "refund_cents", "fee_cents", "net_cents", "journal_id", "imported_at"},
		"FROM processor_settlements WHERE workspace_id = $1", "processor_settlements.id", anyone, nil},
	{"bank_deposits", []string{"id", "bank_code", "deposit_ref", "deposited_on", "total_cents", "recorded_at"},
		"FROM bank_deposits WHERE workspace_id = $1", "bank_deposits.id", anyone, nil},
	{"bank_deposit_matches", []string{"id", "settlement_id", "deposit_id", "deposit_ref", "deposited_on", "cents", "bank_code", "manual", "reason", "journal_id", "matched_email", "matched_at", "reversed_on", "reverse_reason", "reversal_journal_id"},
		"FROM bank_deposit_matches WHERE workspace_id = $1", "bank_deposit_matches.id", anyone, nil},

	// Records whose pages only the owner may open.
	{"menu_price_sources", []string{"product_id", "historical_price_cents", "source"},
		"FROM prospect_menu_items WHERE workspace_id = $1", "product_id", ownerOnly, nil},
	{"books_closed_through", []string{"closed_through", "updated_at"},
		"FROM accounting_period_locks WHERE workspace_id = $1", "closed_through", ownerOnly, nil},
	{"books_close_history", []string{"id", "action", "previous_through", "new_through", "reason", "created_at"},
		"FROM accounting_period_lock_events WHERE workspace_id = $1", "accounting_period_lock_events.id", ownerOnly, nil},
	{"audit_history", []string{"id", "recorded_at", "actor_label", "subject", "subject_id", "action", "fields"},
		"FROM audit_events WHERE workspace_id = $1", "audit_events.id", ownerOnly, nil},
	{"advice_decisions", []string{"id", "kind", "ref", "period", "title", "status", "decided_on", "ask_again_on", "worth_cents", "urgency", "measure", "baseline_cents", "decided_at"},
		"FROM advice_decisions WHERE workspace_id = $1", "id", ownerOnly, nil},
	{"owner_decisions", []string{"id", "kind", "summary", "status", "expires_at"},
		"FROM owner_decisions WHERE workspace_id = $1", "owner_decisions.id", ownerOnly, nil},
	{"owner_decision_history", []string{"decision_id", "from_status", "to_status", "reason", "decided_at"},
		"FROM owner_decision_audit WHERE workspace_id = $1", "decided_at", ownerOnly, nil},
	{"support_access_grants", []string{"id", "scopes", "granted_at", "expires_at", "revoked_at"},
		"FROM support_delegations WHERE workspace_id = $1", "support_delegations.id", ownerOnly, nil},
}
