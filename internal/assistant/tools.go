package assistant

// Tool is one typed capability the tenant assistant really has today. The
// action coverage manifest (docs/action-coverage.json, #694) may name only
// tools listed in Tools, so a page action is never advertised as AI-ready
// when no tool backs it.
type Tool struct {
	// Name is the tool's stable name, as the manifest writes it.
	Name string
	// Autonomy is the most the assistant may do with it: "read" answers
	// questions without changing anything; "draft-approve" prepares a
	// change that a signed-in person must review and confirm.
	Autonomy string
	// Permission is who may use it, in the manifest's words.
	Permission string
	// Intent is the model intent that selects the tool, if any.
	Intent Intent
	// Endpoint is the authenticated route that runs or commits it.
	Endpoint string
}

// Tools lists every typed tenant tool. None of them writes on its own:
// drafts are committed only by a person (#567), and nothing here can act
// as a platform administrator.
var Tools = []Tool{
	{Name: "record_sale", Autonomy: "draft-approve", Permission: "member", Intent: IntentSale, Endpoint: "POST /assistant/drafts/{id}/{action}"},
	// Reads an invoice into lines matched to the catalog; nothing is received (#572).
	{Name: "supplier_invoice", Autonomy: "read", Permission: "owner-admin", Intent: IntentSupplierInvoice, Endpoint: "POST /assistant/command"},
	{Name: "gross_profit", Autonomy: "read", Permission: "owner-admin", Intent: IntentGrossProfit, Endpoint: "POST /assistant/command"},
	{Name: "product_photo", Autonomy: "draft-approve", Permission: "signed-in", Endpoint: "POST /assistant/product-photo"},
	// Business memory and profitability advice (#642, #652). Recommendations
	// come from fixed rules over the business's records; a model writes no
	// figure. Aum can only propose a memory; a person confirms, corrects or
	// forgets it on /aum/memory.
	{Name: "recall_business_context", Autonomy: "read", Permission: "member", Endpoint: "POST /assistant/tools/{tool}"},
	{Name: "profit_recommendations", Autonomy: "read", Permission: "owner-admin", Endpoint: "POST /assistant/tools/{tool}"},
	{Name: "propose_memory", Autonomy: "draft-approve", Permission: "member", Endpoint: "POST /assistant/tools/{tool}"},
	{Name: "outcome_report", Autonomy: "read", Permission: "owner-admin", Endpoint: "POST /assistant/tools/{tool}"},
	{Name: "watch_decision_outcome", Autonomy: "draft-approve", Permission: "owner-admin", Endpoint: "POST /assistant/tools/{tool}"},
	{Name: "measure_decision_outcome", Autonomy: "draft-approve", Permission: "owner-admin", Endpoint: "POST /assistant/tools/{tool}"},
}

// LookupTool returns the tool called name.
func LookupTool(name string) (Tool, bool) {
	for _, t := range Tools {
		if t.Name == name {
			return t, true
		}
	}
	return Tool{}, false
}
