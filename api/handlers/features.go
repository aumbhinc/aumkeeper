package handlers

import (
	"html/template"
	"net/http"

	"aumkeeper/internal/render"
)

// FeaturesHandler serves the public page for each part of AumKeeper:
// GET /features/{module}, where module is orders, products, customers
// or staff. Each page explains the problem, what changes, and the
// details, and ends with the same sign-up form as the home page.
type FeaturesHandler struct {
	Renderer *render.Renderer
}

func NewFeaturesHandler(renderer *render.Renderer) *FeaturesHandler {
	return &FeaturesHandler{Renderer: renderer}
}

func (h *FeaturesHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	page, ok := FeaturePage(r.PathValue("module"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	h.Renderer.OK(w, "feature", &render.RenderData{
		Title:       page.MetaTitle,
		Description: page.MetaDescription,
		Page:        "feature-" + page.Slug,
		Feature:     page,
	})
}

// FeatureSlugs lists the feature pages in menu order.
var FeatureSlugs = []string{"orders", "products", "customers", "staff"}

// FeaturePage returns the content of one feature page, with links to
// the other three filled in.
func FeaturePage(slug string) (render.FeaturePage, bool) {
	p, ok := featurePages[slug]
	if !ok {
		return render.FeaturePage{}, false
	}
	p.Slug = slug
	p.Others = nil
	for _, s := range FeatureSlugs {
		if s == slug {
			continue
		}
		o := featurePages[s]
		p.Others = append(p.Others, render.FeatureLink{Slug: s, Name: o.Name, Line: o.OtherLine, Icon: o.Icon})
	}
	return p.FeaturePage, true
}

const (
	iconCart  = template.HTML(`<circle cx="9" cy="21" r="1"/><circle cx="20" cy="21" r="1"/><path d="M1 1h4l2.7 13.4a2 2 0 0 0 2 1.6h9.7a2 2 0 0 0 2-1.6L23 6H6"/>`)
	iconBox   = template.HTML(`<path d="M21 16V8l-9-5-9 5v8l9 5z"/><path d="M3.3 7L12 12l8.7-5M12 22V12"/>`)
	iconUsers = template.HTML(`<path d="M17 21v-2a4 4 0 0 0-4-4H5a4 4 0 0 0-4 4v2"/><circle cx="9" cy="7" r="4"/><path d="M23 21v-2a4 4 0 0 0-3-3.9M16 3.1a4 4 0 0 1 0 7.8"/>`)
	iconStar  = template.HTML(`<path d="M12 2l3 6.5 7 .8-5.2 4.8 1.4 7L12 17.8 5.8 21.1l1.4-7L2 9.3l7-.8z"/>`)
)

type featureContent struct {
	render.FeaturePage
	// OtherLine describes this page in one line on the other pages.
	OtherLine string
}

type pt = render.FeaturePoint
type row = render.FeatureMockRow

// Every claim here describes what the app does today. Check the code
// before adding one.
var featurePages = map[string]featureContent{
	"orders": {
		OtherLine: "Take orders, send invoices and record every payment.",
		FeaturePage: render.FeaturePage{
			Name:            "Orders & invoices",
			Icon:            iconCart,
			MetaTitle:       "Orders & invoices · AumKeeper",
			MetaDescription: "Take orders in a few taps, invoice in one, and record payments in full or in parts by cash, card, check, bank transfer, Zelle and more. Always know who owes you what.",
			Headline:        "Turn sales into cash you can account for.",
			Lead:            "Orders in a few taps, invoices in one, and every payment tracked, whether it comes in full or in parts, in cash or by Zelle. Always know who owes you what.",
			Mock: render.FeatureMock{Title: "Invoice INV-0007 · Rivera Wholesale", Rows: []row{
				{Label: "Total", Value: "$1,284.50"},
				{Label: "Cash · Dec 2", Value: "−$500.00"},
				{Label: "Zelle · Dec 5", Value: "−$500.00"},
				{Label: "Balance due", Value: "$284.50", Tag: "Part paid", TagKind: "part", Strong: true},
			}},
			ProblemIntro: "Most small businesses lose money in the gap between taking an order and getting paid for it.",
			Problems: []pt{
				{Title: "Orders live in texts, notebooks and memory.", Body: "Someone calls, someone texts, someone walks in. By Friday nobody is sure what was promised, at what price, or whether it went out."},
				{Title: "Invoices are slow, so money is slow.", Body: "Typing up invoices in a word processor takes time you don't have, so they go out late, and the money comes in late."},
				{Title: "Partial payments get lost.", Body: "$500 in cash today, a Zelle next week, a check after that. Keeping the balance straight in your head or a spreadsheet is how money slips away."},
			},
			BenefitsTitle: "What changes with AumKeeper.",
			Benefits: []pt{
				{Title: "Every order in one place", Body: "Phone, walk-in or wholesale, each order gets a number, its customer, its items and prices, and a clear status: open, fulfilled or cancelled."},
				{Title: "Invoice in one tap", Body: "Turn any order into an invoice with a due date, and download a clean PDF to print, text or email."},
				{Title: "Get paid the way customers pay", Body: "Record payments in full or in parts: cash, card, check, bank transfer, Zelle, Venmo, Cash App, PayPal. The balance updates itself, and the invoice is marked paid when it's settled."},
				{Title: "Know who owes you", Body: "Outstanding and overdue totals at the top of your invoices, and each customer's unpaid balance on their page."},
			},
			Details: []pt{
				{Title: "Numbered orders", Body: "ORD-0001 and up, each with its date, customer, items and notes."},
				{Title: "Items from your catalog", Body: "Pick products with their SKU and price, and the total adds itself up."},
				{Title: "Stock that follows orders", Body: "Items come out of stock when you sell and go back if an order is cancelled."},
				{Title: "Fulfil or cancel", Body: "Mark an order fulfilled when it goes out. An invoiced order can't be cancelled by accident."},
				{Title: "Invoice PDF", Body: "Your business, the customer, the items, payments received and the balance due, in a professional PDF."},
				{Title: "Payment history", Body: "Each payment keeps its date, method, a reference such as a check number, and a note. Remove one recorded by mistake and the balance corrects itself."},
				{Title: "Overdue at a glance", Body: "Unpaid invoices past their due date are flagged, so you know who to call."},
				{Title: "Reports and ledger", Body: "Sales, money collected, top products and top customers for any dates, and a ledger you can export to CSV for your accountant."},
			},
			FAQ: []pt{
				{Title: "Do I have to invoice every order?", Body: "No. Invoice the orders that need one, like wholesale or pay-later customers. Other orders stay as orders."},
				{Title: "Which payment methods can I record?", Body: "Cash, card, check, bank transfer (ACH or wire), Zelle, Venmo, Cash App, PayPal, or anything else. Add a reference, like a check number, so you can find it later."},
				{Title: "Does AumKeeper process card payments?", Body: "No. Take payment however you already do, at your card reader, by Zelle or in cash, and record it in AumKeeper. We charge no processing fees."},
				{Title: "What if I record a payment by mistake?", Body: "Remove it. The balance goes back up and the invoice reopens if it was marked paid."},
			},
			Closing: "Take control of your sales and collections.",
		},
	},
	"products": {
		OtherLine: "Prices, costs, margins, photos and stock that keeps itself right.",
		FeaturePage: render.FeaturePage{
			Name:            "Products & stock",
			Icon:            iconBox,
			MetaTitle:       "Products & stock · AumKeeper",
			MetaDescription: "Your catalog with prices, costs, margins and photos, stock that updates with every order, low-stock alerts, and a PDF catalog to share with customers.",
			Headline:        "Protect your inventory. Make better pricing decisions.",
			Lead:            "Your whole catalog with prices, costs, margins and photos, and stock counts that keep themselves up to date with every order.",
			Mock: render.FeatureMock{Title: "Products", Rows: []row{
				{Label: "Oat milk · 1 L", Value: "$4.50", Tag: "3 left", TagKind: "late"},
				{Label: "Cold brew · 12 oz", Value: "$5.25", Tag: "48 in stock", TagKind: "ok"},
				{Label: "Everything bagel", Value: "$2.75", Tag: "62% margin", TagKind: "part"},
			}},
			ProblemIntro: "Stock and prices drift out of date fast when nobody has time to keep them right.",
			Problems: []pt{
				{Title: "You find out you're out when a customer asks.", Body: "Stock counts live on a shelf or in someone's head, so reorders happen too late and sales walk out the door."},
				{Title: "Nobody's sure what each item really makes.", Body: "Costs go up, prices stay the same, and the margin you think you have isn't the one you're getting."},
				{Title: "Your catalog is scattered.", Body: "Prices in one place, photos on a phone, descriptions nowhere. Sending a customer your product list takes an afternoon."},
			},
			BenefitsTitle: "What changes with AumKeeper.",
			Benefits: []pt{
				{Title: "Stock that updates with sales", Body: "Every order takes items out of stock and a cancelled order puts them back. No end-of-day counting just to stay current."},
				{Title: "Reorder before you run out", Body: "Set a reorder level for each product, and your dashboard warns you when stock falls to it."},
				{Title: "See your margins", Body: "Enter what you pay and what you charge, and AumKeeper shows the margin on every product."},
				{Title: "A catalog you can share in a minute", Body: "Download your catalog as a PDF with photos and prices, or email it to a customer from the app. Your costs stay private."},
			},
			Details: []pt{
				{Title: "SKU, name and description", Body: "Everything you need to tell products apart, on screen and on paper."},
				{Title: "Categories", Body: "Group your products and filter the list by category in one tap."},
				{Title: "Your units", Body: "Sell by the each, the box, the pound, or whatever unit you use."},
				{Title: "Photos", Body: "Snap a photo with your phone or upload one. It shows in your list and in your catalog."},
				{Title: "Price, cost and margin", Body: "Margins are worked out for you, so pricing decisions take seconds."},
				{Title: "Stock and reorder levels", Body: "Current stock for every product, with low-stock warnings on your dashboard."},
				{Title: "Active or inactive", Body: "Hide products you no longer sell without losing their sales history."},
				{Title: "Fast search", Body: "Find any product by name, SKU or category as you type."},
			},
			FAQ: []pt{
				{Title: "Does stock go down when I sell?", Body: "Yes. Every order takes its items out of stock, and cancelling the order puts them back."},
				{Title: "Can customers see my costs?", Body: "No. Only your team sees costs and margins. The catalog you share shows products, photos and prices."},
				{Title: "How many products can I add?", Body: "As many as you like. Every plan includes unlimited products."},
			},
			Closing: "Put your inventory to work for your bottom line.",
		},
	},
	"customers": {
		OtherLine: "Every customer with their orders, invoices and balance.",
		FeaturePage: render.FeaturePage{
			Name:            "Customers",
			Icon:            iconUsers,
			MetaTitle:       "Customers · AumKeeper",
			MetaDescription: "Every customer on one page: contact details, notes, orders, total sales and unpaid balance. Search in seconds, and call or email in one tap.",
			Headline:        "Build stronger customer relationships. Keep track of what you are owed.",
			Lead:            "Contact details, notes, orders, sales and what they still owe, together on one page. Call or email them right from your phone.",
			Mock: render.FeatureMock{Title: "Rivera Wholesale", Rows: []row{
				{Label: "Orders", Value: "24"},
				{Label: "Total sales", Value: "$18,420.00"},
				{Label: "Last order", Value: "Dec 5"},
				{Label: "Unpaid", Value: "$284.50", Tag: "1 invoice", TagKind: "late", Strong: true},
			}},
			ProblemIntro: "Your customers are your business, but what you know about them is spread all over the place.",
			Problems: []pt{
				{Title: "Customer details are everywhere.", Body: "Phone contacts, old emails, a notebook by the register. Finding an address or a number takes longer than it should."},
				{Title: "You can't see the whole relationship.", Body: "How much does this customer buy? When did they last order? Do they owe you? Answering means digging through receipts."},
				{Title: "Follow-ups fall through the cracks.", Body: "Without a clear list of who owes what, unpaid invoices get forgotten and good customers go quiet."},
			},
			BenefitsTitle: "What changes with AumKeeper.",
			Benefits: []pt{
				{Title: "One page per customer", Body: "Contact details, address and notes, with their orders and invoices right underneath."},
				{Title: "Know who owes you", Body: "Each customer shows their unpaid balance and how many invoices are open, and you can list everyone who owes you."},
				{Title: "Know your best customers", Body: "Total sales, number of orders and last order date for each customer, and your top customers in reports."},
				{Title: "Reach out in one tap", Body: "Call or email from their page, or send them your product catalog."},
			},
			Details: []pt{
				{Title: "People and companies", Body: "Keep a person, a company, or both, with email and phone."},
				{Title: "Addresses", Body: "Street, city, state and ZIP, ready for deliveries and invoices."},
				{Title: "Notes", Body: "Delivery instructions, preferences, anything your team should know."},
				{Title: "Recent orders", Body: "Their latest orders with status and invoice, one tap to open."},
				{Title: "Open orders and balances", Body: "See what's still in progress and what's still unpaid."},
				{Title: "Active or inactive", Body: "Set aside customers you no longer serve, without losing their history."},
				{Title: "Fast search", Body: "Find anyone by name, company, email or phone as you type."},
				{Title: "Send your catalog", Body: "Email your product catalog to a customer from the app."},
			},
			FAQ: []pt{
				{Title: "Do my customers get a login?", Body: "No. Customers are records for your business. Only you and the team members you invite sign in."},
				{Title: "What happens to a customer I stop working with?", Body: "Mark them inactive. Their orders, invoices and history stay, and they're out of your way."},
				{Title: "How many customers can I add?", Body: "As many as you like. Every plan includes unlimited customers."},
			},
			Closing: "Make every customer relationship count.",
		},
	},
	"staff": {
		OtherLine: "Tasks, time clock, fair scorecards, training and payroll prep.",
		FeaturePage: render.FeaturePage{
			Name:            "Staff",
			Icon:            iconStar,
			MetaTitle:       "Staff · AumKeeper",
			MetaDescription: "Assign tasks, track time, rate finished work and coach your team, with fair scorecards for everyone and payroll hours ready for your accountant.",
			Headline:        "Build a team you can trust, even when you are away.",
			Lead:            "Assign tasks, track time, rate finished work and coach people up. Fair scorecards for everyone, and payroll hours ready for your accountant.",
			Mock: render.FeatureMock{Title: "Leaderboard · this month", Rows: []row{
				{Label: "1 · Jane Doe", Value: "4.6 ★", Tag: "92% on time", TagKind: "ok"},
				{Label: "2 · Marco Ruiz", Value: "4.4 ★", Tag: "88% on time", TagKind: "ok"},
				{Label: "3 · Ann Kim", Value: "3.9 ★", Tag: "In training", TagKind: "train"},
			}},
			ProblemIntro: "Running a team is hard when you can't be there all day, every day.",
			Problems: []pt{
				{Title: "You can't be everywhere.", Body: "When you're not in the store, you don't really know what got done, or how well it was done."},
				{Title: "Feedback runs on gut feeling.", Body: "Reviews happen once a year, if ever, and they're based on what you remember, not what happened."},
				{Title: "Hours and pay are a weekly headache.", Body: "Paper timesheets, guessing at overtime, and texting hours to your accountant."},
			},
			BenefitsTitle: "What changes with AumKeeper.",
			Benefits: []pt{
				{Title: "Clear work, clear owners", Body: "Every task has a person, a priority and a due date, so nothing is \"someone else's job\"."},
				{Title: "Fair scorecards", Body: "Rate finished work on completion, quality, time management and consistency. Scores come only from real ratings, and cancelled work never counts against anyone."},
				{Title: "Coach, don't just judge", Body: "When someone needs help, give them a training plan with videos and photos, and track it like any other task."},
				{Title: "Hours you can trust", Body: "A time clock on any phone or shared device, weekly timesheets with overtime, and hours and gross pay ready for each pay period."},
			},
			Details: []pt{
				{Title: "Tasks", Body: "To do, in progress, done or cancelled, with priority, due date and notes."},
				{Title: "Time clock", Body: "Staff clock in and out on a shared device. No account needed for each person."},
				{Title: "Timesheets", Body: "Weekly hours with overtime, and a CSV export for your payroll service."},
				{Title: "Ratings", Body: "Rate each finished task in a few taps, with an optional comment."},
				{Title: "Scorecards and leaderboard", Body: "Average rating, tasks completed and on-time rate for each person, ranked and filterable, with trends over time."},
				{Title: "Training plans", Body: "Step-by-step plans with videos and photos, assigned as training tasks."},
				{Title: "Staff records", Body: "Role, contact details, wage, and pay frequency for gross payroll preparation."},
				{Title: "Roles", Body: "Staff can rate teammates and view their own scorecards. Owners and admins can view team-wide scores and see who submitted each rating."},
			},
			FAQ: []pt{
				{Title: "Does every staff member need an account?", Body: "No. Staff records and sign-ins are separate. Invite the people who should use the app; everyone else can still get tasks, clock in and have a scorecard."},
				{Title: "Does AumKeeper run payroll?", Body: "No. It prepares hours, overtime and gross pay for each pay period, so your accountant or payroll service can pay people quickly."},
				{Title: "Is my staff's information safe?", Body: "AumKeeper uses one-time email links for sign-in and keeps each business’s data separate. The staff form omits Social Security numbers."},
			},
			Closing: "Build a team you can count on.",
		},
	},
}
