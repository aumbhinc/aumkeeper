package handlers

import (
	"context"
	"net/http"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
)

// IndustriesHandler serves a public page for each kind of shop AumKeeper is
// built for: GET /for/{slug}. Each page uses the feature page layout, speaks
// to that shop's day, and links to the feature pages. Only features that
// exist are described.
type IndustriesHandler struct {
	Renderer *render.Renderer
}

func NewIndustriesHandler(renderer *render.Renderer) *IndustriesHandler {
	return &IndustriesHandler{Renderer: renderer}
}

func (h *IndustriesHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	page, ok := IndustryPage(r.PathValue("slug"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	h.Renderer.OK(w, "feature", &render.RenderData{
		Title:       page.MetaTitle,
		Description: page.MetaDescription,
		Page:        "industry-" + page.Slug,
		Feature:     page,
	})
}

// NewIndustryWorkflowClicks counts only clicks for published workflows and
// accepts no visitor data. Counting is independent of link navigation.
func NewIndustryWorkflowClicks(record func(context.Context, string, string)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		slug, action := r.PathValue("slug"), r.PathValue("action")
		if industryPages[slug].Workflow == nil || (action != "demo" && action != "tool") {
			http.NotFound(w, r)
			return
		}
		if record != nil {
			record(r.Context(), slug, action)
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

// IndustrySlugs lists the shop-type pages, for the sitemap and footer.
var IndustrySlugs = []string{"convenience-stores", "liquor-stores", "smoke-shops", "grocery-stores", "wholesale-distributors"}

// IndustryPage returns one shop-type page, with links to the feature pages.
func IndustryPage(slug string) (render.FeaturePage, bool) {
	p, ok := industryPages[slug]
	if !ok {
		return render.FeaturePage{}, false
	}
	p.Slug = slug
	if !domain.EarlyAccess {
		faq := make([]pt, len(p.FAQ))
		copy(faq, p.FAQ)
		for i := range faq {
			if faq[i].Title == "What does it cost?" {
				faq[i].Body = "Try every feature free for a month, then choose a plan. See pricing on our home page."
			}
		}
		p.FAQ = faq
	}
	p.Others = nil
	for _, s := range FeatureSlugs {
		o := featurePages[s]
		p.Others = append(p.Others, render.FeatureLink{Slug: s, Name: o.Name, Line: o.OtherLine, Icon: o.Icon})
	}
	return p, true
}

// Shared lines, so every page describes a feature the same way.
var (
	ptPINLogin   = pt{Title: "Store login with a PIN", Body: "Staff tap a 4-digit PIN on the store's tablet to clock in, see their shifts and tasks, and tap Done. No accounts or passwords for each person."}
	ptSchedule   = pt{Title: "Weekly schedule", Body: "Plan shifts, copy last week, publish, and see hours and estimated labor cost before the week starts."}
	ptChecklists = pt{Title: "Opening and closing checklists", Body: "Daily lists your team ticks off, with who did each item and when."}
	ptRestock    = pt{Title: "Know what to reorder", Body: "Set a reorder level on each product and see everything running low on one list, also in your daily email."}
	ptDailyEmail = pt{Title: "A daily email", Body: "Sales, overdue tasks and what to restock, in your inbox each morning."}
	ptPayroll    = pt{Title: "Hours ready for payroll", Body: "Time clock, weekly timesheets with overtime, and gross pay ready for your accountant."}
	ptBarcodes   = pt{Title: "Barcodes and packs", Body: "Scan to add items to a sale, and sell by the unit or by the case with its own price."}
	ptPayments   = pt{Title: "Any way they pay", Body: "Record cash, card, check and other payments, split across methods, with change worked out for you."}
	ptCash       = pt{Title: "Cash drawer", Body: "Open with a starting amount, record cash in and out, and close with what should be in the drawer."}
	ptWholesale  = pt{Title: "Retail and wholesale prices", Body: "Give each customer a price level, so wholesale buyers get wholesale prices automatically."}
	ptResale     = pt{Title: "Resale certificates on file", Body: "Collect each wholesale buyer's resale certificate by text or email, track its expiry, and mark it verified."}
	ptInvoices   = pt{Title: "Invoices and balances", Body: "Invoice orders, record payments, and see who owes you and how much."}
	ptTasks      = pt{Title: "Tasks with proof", Body: "Assign work with photos and how-to videos, track issues inside a task, and check it before it counts as done."}
)

var industryPages = map[string]render.FeaturePage{
	"convenience-stores": {
		Workflow: &render.IndustryWorkflow{
			Title:       "From the counter to the shelf",
			Description: "Ring up two bottles, check how many are left in the cooler, and see the cash total on the receipt. Use the margin calculator to see how much of the selling price is left after product cost.",
			ToolLabel:   "Check your product margin",
		},
		Name:            "For convenience stores",
		Icon:            iconCart,
		MetaTitle:       "Software for convenience stores · AumKeeper",
		MetaDescription: "Sales, inventory, reorders, staff schedules, a PIN time clock and opening and closing checklists for convenience stores, in one simple app.",
		Headline:        "Run your convenience store from one app, even when you're not behind the counter.",
		Lead:            "Ring up sales, know what's running low, schedule your team and see who opened and closed the store. Your staff clock in with a PIN.",
		Mock: render.FeatureMock{Title: "Today · Corner Market", Rows: []row{
			{Label: "Sales", Value: "$2,184.30", Strong: true},
			{Label: "To reorder", Value: "6 products", Tag: "Restock", TagKind: "late"},
			{Label: "Opening checklist", Value: "Done 6:52am", Tag: "Sam", TagKind: "ok"},
			{Label: "On the clock", Value: "2 people"},
		}},
		ProblemIntro: "Long hours, thin margins, and a team that changes every few months.",
		Problems: []pt{
			{Title: "You only find out you're out of stock when a customer asks.", Body: "Best sellers run out between deliveries, and the order sheet lives in someone's head."},
			{Title: "You can't be there for every shift.", Body: "Was the store opened on time? Was the cooler cleaned? You find out later, or not at all."},
			{Title: "Scheduling and hours eat your evenings.", Body: "Texts about who works when, paper timesheets, and guessing at overtime."},
		},
		BenefitsTitle: "What changes with AumKeeper.",
		Benefits:      []pt{ptRestock, ptPINLogin, ptChecklists, ptSchedule},
		Details: []pt{ptBarcodes, ptPayments, ptCash, ptTasks, ptPayroll, ptDailyEmail,
			{Title: "On any device", Body: "Works in the browser on a phone, tablet or the computer you already have."},
			{Title: "Your data, your business", Body: "Each business's data is kept separate, and you can export everything anytime."}},
		FAQ: []pt{
			{Title: "Do I need new hardware?", Body: "No. AumKeeper runs in the browser on a phone, tablet or computer you already have."},
			{Title: "Do my staff need their own logins?", Body: "No. Give each person a 4-digit PIN for the store login. Only the people who manage the store need an account."},
			{Title: "What does it cost?", Body: "AumKeeper is free during early access, with every feature included."},
		},
		Closing: "Spend less time chasing the store and more time growing it.",
	},
	"liquor-stores": {
		Name:            "For liquor stores",
		Icon:            iconBox,
		MetaTitle:       "Software for liquor stores · AumKeeper",
		MetaDescription: "Inventory by the bottle and the case, reorder lists, wholesale accounts, staff schedules and a PIN time clock for liquor stores.",
		Headline:        "Know your stock by the bottle and the case.",
		Lead:            "Sell singles or cases, see what to reorder before the weekend, keep wholesale accounts and their paperwork straight, and schedule your team.",
		Mock: render.FeatureMock{Title: "Reorder · this week", Rows: []row{
			{Label: "Tito's 750ml", Value: "4 left", Tag: "Reorder", TagKind: "late"},
			{Label: "Modelo 12-pack", Value: "9 cases"},
			{Label: "House red, case", Value: "2 cases", Tag: "Reorder", TagKind: "late"},
			{Label: "Restaurant accounts", Value: "3 owe $1,240"},
		}},
		ProblemIntro: "A big catalog, busy weekends, and accounts that buy on credit.",
		Problems: []pt{
			{Title: "Counting stock takes forever.", Body: "Hundreds of products, singles and cases, and a reorder that's mostly guesswork."},
			{Title: "Accounts and their paperwork pile up.", Body: "Bars and restaurants buy wholesale, pay later, and their resale certificates live in a folder somewhere."},
			{Title: "Weekend shifts are hard to cover.", Body: "Last-minute texts, people double-booked, and no clear view of labor cost."},
		},
		BenefitsTitle: "What changes with AumKeeper.",
		Benefits:      []pt{ptBarcodes, ptRestock, ptWholesale, ptSchedule},
		Details:       []pt{ptResale, ptInvoices, ptPayments, ptCash, ptPINLogin, ptChecklists, ptPayroll, ptDailyEmail},
		FAQ: []pt{
			{Title: "Can I price a case differently from singles?", Body: "Yes. Add a pack, like a 12-pack or a case, with its own price, and sell it by scanning or picking it."},
			{Title: "Can I sell to bars and restaurants?", Body: "Yes. Set them to wholesale prices, invoice orders, record payments, and keep their resale certificate on file."},
			{Title: "What does it cost?", Body: "AumKeeper is free during early access, with every feature included."},
		},
		Closing: "Keep the shelves full and the accounts paid.",
	},
	"smoke-shops": {
		Name:            "For smoke and vape shops",
		Icon:            iconBox,
		MetaTitle:       "Software for smoke and vape shops · AumKeeper",
		MetaDescription: "Inventory with barcodes and reorder alerts, staff schedules, a PIN time clock and opening and closing checklists for smoke and vape shops.",
		Headline:        "Fast-moving stock, small team, one simple app.",
		Lead:            "Scan items into a sale, see what's selling and what to reorder, and know your shifts are covered, without spreadsheets.",
		Mock: render.FeatureMock{Title: "Running low", Rows: []row{
			{Label: "Disposables, mint", Value: "3 left", Tag: "Reorder", TagKind: "late"},
			{Label: "Rolling papers", Value: "2 boxes", Tag: "Reorder", TagKind: "late"},
			{Label: "Grinders", Value: "14 left"},
			{Label: "Closing checklist", Value: "Done 10:04pm", Tag: "Alex", TagKind: "ok"},
		}},
		ProblemIntro: "New products every week and margins that depend on not running out.",
		Problems: []pt{
			{Title: "Hot items sell out without warning.", Body: "By the time you notice, customers have gone down the street."},
			{Title: "You don't know what's really selling.", Body: "Without sales by product, it's hard to know what to reorder and what to drop."},
			{Title: "Opening and closing depend on who's working.", Body: "Cash counts, displays and lockup happen differently every night."},
		},
		BenefitsTitle: "What changes with AumKeeper.",
		Benefits:      []pt{ptBarcodes, ptRestock, ptChecklists, ptPINLogin},
		Details: []pt{ptPayments, ptCash, ptSchedule, ptTasks, ptPayroll, ptDailyEmail,
			{Title: "Reports", Body: "Sales, margins and top products by day, week or month."},
			{Title: "Catalog and online shop", Body: "Send customers your product catalog, or share your products and prices in an online shop."}},
		FAQ: []pt{
			{Title: "Can staff use it without an account?", Body: "Yes. They sign in on the store's device with a 4-digit PIN and see only their own day."},
			{Title: "Can I scan barcodes?", Body: "Yes. Add barcodes to products and scan them into a sale."},
			{Title: "What does it cost?", Body: "AumKeeper is free during early access, with every feature included."},
		},
		Closing: "Stay stocked, stay staffed, stay in control.",
	},
	"grocery-stores": {
		Workflow: &render.IndustryWorkflow{
			Title:       "See stock change as you sell",
			Description: "Follow a packaged item from the shelf to the receipt. The sample sale takes two bottles out of stock. Use the margin calculator to compare what you paid for an item with what you sell it for.",
			ToolLabel:   "Compare cost and selling price",
		},
		Name:            "For small grocery stores",
		Icon:            iconCart,
		MetaTitle:       "Software for small grocery stores · AumKeeper",
		MetaDescription: "Sales, inventory by unit and case, reorder lists, customer accounts, staff schedules and daily checklists for small and independent grocers.",
		Headline:        "The tools big grocers have, sized for your store.",
		Lead:            "Sell by the unit or the case, see what to reorder, keep house accounts, schedule your team and make sure the daily jobs get done.",
		Mock: render.FeatureMock{Title: "This week", Rows: []row{
			{Label: "Sales", Value: "$14,920.00", Strong: true},
			{Label: "To reorder", Value: "11 products", Tag: "Restock", TagKind: "late"},
			{Label: "Scheduled", Value: "126 hours"},
			{Label: "House accounts", Value: "5 owe $860"},
		}},
		ProblemIntro: "Thousands of items, regulars who run a tab, and a team juggling shifts.",
		Problems: []pt{
			{Title: "Ordering is a weekly guessing game.", Body: "Too much of what doesn't sell, not enough of what does."},
			{Title: "House accounts are on paper.", Body: "Regulars and restaurants buy on account, and keeping track of who owes what is a chore."},
			{Title: "The daily jobs slip.", Body: "Produce rotation, temperature checks and cleaning depend on who remembers."},
		},
		BenefitsTitle: "What changes with AumKeeper.",
		Benefits:      []pt{ptRestock, ptInvoices, ptChecklists, ptSchedule},
		Details:       []pt{ptBarcodes, ptPayments, ptCash, ptWholesale, ptPINLogin, ptTasks, ptPayroll, ptDailyEmail},
		FAQ: []pt{
			{Title: "Can customers buy on account?", Body: "Yes. Invoice their orders, record payments as they come in, and see each customer's balance."},
			{Title: "Can I track daily food-safety jobs?", Body: "Yes. Make a checklist, like temperature checks or produce rotation, and see who did each item and when."},
			{Title: "What does it cost?", Body: "AumKeeper is free during early access, with every feature included."},
		},
		Closing: "Run a tighter store without working longer hours.",
	},
	"wholesale-distributors": {
		Name:            "For wholesale distributors",
		Icon:            iconUsers,
		MetaTitle:       "Software for small wholesale distributors · AumKeeper",
		MetaDescription: "Wholesale pricing, orders and invoices, customer balances, resale certificate collection, inventory by the case, and a team schedule for small distributors.",
		Headline:        "Wholesale orders, invoices and resale certificates, all in one place.",
		Lead:            "Give every account the right price, invoice and get paid, collect resale certificates by text, and know your stock by the case.",
		Mock: render.FeatureMock{Title: "Rivera Wholesale", Rows: []row{
			{Label: "Price level", Value: "Wholesale"},
			{Label: "Resale certificate", Value: "On file", Tag: "Expires Jun 30", TagKind: "ok"},
			{Label: "Open orders", Value: "2"},
			{Label: "Unpaid", Value: "$1,284.50", Tag: "2 invoices", TagKind: "late", Strong: true},
		}},
		ProblemIntro: "Dozens of accounts, each with their own terms and paperwork.",
		Problems: []pt{
			{Title: "Resale certificates are a compliance headache.", Body: "Chasing PDFs by email, and no idea which ones have expired until an audit."},
			{Title: "Who owes what?", Body: "Invoices in one place, payments in another, and follow-ups that slip."},
			{Title: "Pricing mistakes cost money.", Body: "Retail prices on wholesale orders, or the other way around."},
		},
		BenefitsTitle: "What changes with AumKeeper.",
		Benefits: []pt{ptResale, ptWholesale, ptInvoices,
			{Title: "Orders by the case", Body: "Sell by the unit or the case, with stock going down as you sell and back up if an order is cancelled."}},
		Details: []pt{ptBarcodes, ptPayments, ptRestock, ptSchedule, ptTasks, ptPINLogin, ptPayroll, ptDailyEmail},
		FAQ: []pt{
			{Title: "How do customers send their resale certificate?", Body: "Send them a link by email or text. They take a photo or upload a PDF from their phone, without an account."},
			{Title: "Will I know when a certificate expires?", Body: "Yes. Each account shows whether its certificate is on file, expiring soon, expired or missing."},
			{Title: "What does it cost?", Body: "AumKeeper is free during early access, with every feature included."},
		},
		Closing: "Spend your time selling, not chasing paperwork.",
	},
}
