package aum

// Aum's business memory and profitability advice against a real database
// (#642, #652): recommendations use the business's own records, two
// businesses stay apart, a person's private memory and Aum's unconfirmed
// proposals are never used, an incorrect memory can be corrected, facts and
// assumptions are told apart, and the outcome ledger can only hold what
// the records show.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/aum/advice"
	"aumkeeper/internal/aum/memory"
)

var ctxNow = time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

type ctxEnv struct {
	*fixture
	tools ContextTools
	reg   *Registry
	mem   *memory.Store
}

func newCtxEnv(t *testing.T, schema string) *ctxEnv {
	t.Helper()
	f := newFixture(t, schema)
	mem := memory.NewStore(f.pool)
	ct := ContextTools{Memory: mem, Advice: &advice.PG{Pool: f.pool, Memory: mem}, Now: func() time.Time { return ctxNow }}
	reg, err := NewRegistry(ct.Tools()...)
	if err != nil {
		t.Fatal(err)
	}
	return &ctxEnv{fixture: f, tools: ct, reg: reg, mem: mem}
}

// call runs a tool the way the executor does: authorize, then run.
func (e *ctxEnv) call(t *testing.T, name string, a Actor, input string) (json.RawMessage, error) {
	t.Helper()
	tool, ok := e.reg.Lookup(name)
	if !ok {
		t.Fatalf("tool %s is not registered", name)
	}
	if err := tool.Authorize(context.Background(), a); err != nil {
		return nil, err
	}
	out, err := tool.Run(context.Background(), a, json.RawMessage(input))
	if err == nil && tool.Verify != nil {
		if verr := tool.Verify(context.Background(), a, out); verr != nil {
			t.Fatalf("%s: verify failed: %v", name, verr)
		}
	}
	return out, err
}

func (e *ctxEnv) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := e.pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%v\n%s", err, sql)
	}
}

func (e *ctxEnv) customer(t *testing.T, ws int) int64 {
	t.Helper()
	var id int64
	if err := e.pool.QueryRow(context.Background(),
		`INSERT INTO customers (workspace_id, first_name, last_name) VALUES ($1, 'Walk-in', 'Customer') RETURNING id`, ws).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// product adds an active product. Prices and costs are decimal literals.
func (e *ctxEnv) product(t *testing.T, ws int, sku, name, price, cost string, stock, reorder int, created string) int64 {
	t.Helper()
	var id int64
	err := e.pool.QueryRow(context.Background(), fmt.Sprintf(`INSERT INTO products
		(workspace_id, sku, name, price, cost, stock_quantity, reorder_level, status, created_at)
		VALUES ($1, $2, $3, %s, %s, $4, $5, 'active', $6::date) RETURNING id`, price, cost),
		ws, sku, name, stock, reorder, created).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// sale adds one fulfilled order with one line. cost "" records no cost.
func (e *ctxEnv) sale(t *testing.T, ws int, cust int64, num int, date string, prod int64, qty int, price, cost string) int64 {
	t.Helper()
	var oid int64
	if err := e.pool.QueryRow(context.Background(), fmt.Sprintf(`INSERT INTO orders
		(workspace_id, customer_id, number, order_date, status, total, subtotal, tax)
		VALUES ($1, $2, $3, $4::date, 'fulfilled', %d * %s, %d * %s, 0) RETURNING id`, qty, price, qty, price),
		ws, cust, num, date).Scan(&oid); err != nil {
		t.Fatal(err)
	}
	costSQL := "NULL"
	if cost != "" {
		costSQL = cost
	}
	e.exec(t, fmt.Sprintf(`INSERT INTO order_items (order_id, product_id, sku, name, quantity, unit_price, line_total, unit_cost_snapshot)
		SELECT $1::bigint, p.id, p.sku, p.name, $2::int, %s, $2::int * %s, %s FROM products p WHERE p.id = $3::bigint`, price, price, costSQL), oid, qty, prod)
	return oid
}

func day(d string, add int) string {
	t, err := time.Parse("2006-01-02", d)
	if err != nil {
		panic(err)
	}
	return t.AddDate(0, 0, add).Format("2006-01-02")
}

func (e *ctxEnv) remember(t *testing.T, a Actor, n memory.New) memory.Memory {
	t.Helper()
	m, err := e.mem.Remember(context.Background(), memActor(a), n, ctxNow)
	if err != nil {
		t.Fatalf("remember %+v: %v", n, err)
	}
	return m
}

// seedCafe gives shop A a month of realistic sales.
type cafe struct {
	oat, blend, pastry, cold, mug, matcha, chai int64
	blendReturned                               int64
}

func (e *ctxEnv) seedCafe(t *testing.T) cafe {
	t.Helper()
	ws := e.a.ws
	c := cafe{
		oat:    e.product(t, ws, "OAT-1L", "Oat milk 1L", "3.20", "3.60", 40, 10, "2026-08-17"),
		blend:  e.product(t, ws, "BLD-1K", "House blend 1kg", "26.00", "17.50", 25, 5, "2026-08-17"),
		pastry: e.product(t, ws, "PST-BOX", "Pastry box", "18.00", "0", 12, 0, "2026-08-17"),
		cold:   e.product(t, ws, "CB-350", "Cold brew 350ml", "5.00", "2.00", 6, 12, "2026-08-17"),
		mug:    e.product(t, ws, "MUG", "Ceramic mug", "14.00", "6.00", 18, 0, "2026-08-17"),
		matcha: e.product(t, ws, "MAT", "Matcha tin", "30.00", "11.00", 20, 4, "2026-08-17"),
		chai:   e.product(t, ws, "CHAI", "Seasonal chai", "9.00", "4.00", 30, 0, "2026-12-10"),
	}
	cust := e.customer(t, ws)
	n := 0
	next := func() int { n++; return n }
	for i := 1; i <= 12; i++ { // oat milk: 60 units, sold below cost
		e.sale(t, ws, cust, next(), day("2026-11-16", i*2), c.oat, 5, "3.20", "3.60")
	}
	for i := 1; i <= 8; i++ { // blend: 16 units at about 32.7% margin
		e.sale(t, ws, cust, next(), day("2026-11-16", i*3), c.blend, 2, "26.00", "17.50")
	}
	for i := 1; i <= 15; i++ { // cold brew: 45 units, 6 left
		e.sale(t, ws, cust, next(), day("2026-11-16", i*2-1), c.cold, 3, "5.00", "2.00")
	}
	for i := 1; i <= 10; i++ { // pastry: 4 of 10 lines have no cost
		cost := "7.00"
		if i <= 4 {
			cost = ""
		}
		e.sale(t, ws, cust, next(), day("2026-11-16", i*2), c.pastry, 1, "18.00", cost)
	}
	for i := 1; i <= 6; i++ { // matcha: healthy, nothing to flag
		e.sale(t, ws, cust, next(), day("2026-11-16", i*4), c.matcha, 2, "30.00", "11.00")
	}
	// A returned order is left out of per-product figures and disclosed.
	oid := e.sale(t, ws, cust, next(), "2026-12-01", c.blend, 4, "26.00", "17.50")
	e.exec(t, `INSERT INTO sale_reversals (order_id, token, confirmation, kind, reversal_date, reason, actor_email, net_cents, tax_cents)
		VALUES ($1, 'tok-1', repeat('c', 64), 'refund', '2026-12-02', 'damaged', 'owner@shop-a.example', 10400, 0)`, oid)
	c.blendReturned = oid
	// Outside the window, and not fulfilled: neither may count.
	e.sale(t, ws, cust, next(), "2026-10-05", c.mug, 3, "14.00", "6.00")
	e.exec(t, `INSERT INTO orders (workspace_id, customer_id, number, order_date, status, total, subtotal, tax)
		VALUES ($1, $2, $3, '2026-12-10', 'open', 100, 100, 0)`, ws, cust, next())
	return c
}

// seedHardware gives shop B the same SKU and name as A's oat milk, with
// different numbers.
func (e *ctxEnv) seedHardware(t *testing.T) (oat, hammer int64) {
	t.Helper()
	ws := e.b.ws
	oat = e.product(t, ws, "OAT-1L", "Oat milk 1L", "9.00", "2.00", 3, 10, "2026-08-17")
	hammer = e.product(t, ws, "HAM", "Claw hammer", "22.00", "24.00", 50, 5, "2026-08-17")
	cust := e.customer(t, ws)
	for i := 1; i <= 10; i++ {
		e.sale(t, ws, cust, i, day("2026-11-16", i*2), oat, 7, "9.00", "2.00")
	}
	for i := 1; i <= 5; i++ {
		e.sale(t, ws, cust, 10+i, day("2026-11-16", i*5), hammer, 2, "22.00", "24.00")
	}
	return oat, hammer
}

func recs(t *testing.T, out json.RawMessage) advice.Result {
	t.Helper()
	var r advice.Result
	if err := json.Unmarshal(out, &r); err != nil {
		t.Fatal(err)
	}
	return r
}

func pick(t *testing.T, r advice.Result, kind string, product int64) advice.Recommendation {
	t.Helper()
	for _, x := range r.Recommendations {
		if x.Kind == kind && x.ProductID == product {
			return x
		}
	}
	t.Fatalf("no %s recommendation for product %d: %s", kind, product, mustJSON(r))
	return advice.Recommendation{}
}

func mustJSON(v any) string { b, _ := json.Marshal(v); return string(b) }

func TestRecommendationsUseActualRecordsAndStayInsideTheBusiness(t *testing.T) {
	e := newCtxEnv(t, "aum_ctx_recs")
	ctx := context.Background()
	c := e.seedCafe(t)
	hwOat, hammer := e.seedHardware(t)

	goal := e.remember(t, e.a.asOwner(), memory.New{Kind: memory.KindObjective, Content: "Reach a 40% gross margin", Source: memory.SourcePerson,
		Metric: memory.MetricTargetMarginBps, MetricValue: 4000})
	decision := e.remember(t, e.a.asOwner(), memory.New{Kind: memory.KindDecision, Source: memory.SourcePerson,
		Content: "Keep the oat milk price until the supplier deal ends", SourceRef: fmt.Sprintf("product:%d", c.oat)})
	// None of these may change the answer: a private goal, a goal Aum only
	// proposed, and a goal in the other business.
	e.remember(t, e.a.asOwner(), memory.New{Kind: memory.KindObjective, Content: "Private: 99%", Source: memory.SourcePerson, Private: true,
		Metric: memory.MetricTargetMarginBps, MetricValue: 9900})
	e.remember(t, e.a.asMember(), memory.New{Kind: memory.KindObjective, Content: "Aum guess: 90%", Source: memory.SourceAum,
		Metric: memory.MetricTargetMarginBps, MetricValue: 9000})
	e.remember(t, e.b.asOwner(), memory.New{Kind: memory.KindObjective, Content: "Harbor goal: 25%", Source: memory.SourcePerson,
		Metric: memory.MetricTargetMarginBps, MetricValue: 2500})

	out, err := e.call(t, ToolProfitRecommendations, e.a.asOwner(), `{}`)
	if err != nil {
		t.Fatal(err)
	}
	r := recs(t, out)

	loss := pick(t, r, advice.KindLossMaking, c.oat)
	if loss.AtStakeCents == nil || *loss.AtStakeCents != 2400 {
		t.Fatalf("oat milk loss = %v, want 2400 (60 units: $192.00 revenue, $216.00 cost)", loss.AtStakeCents)
	}
	var sawDecision bool
	for _, cl := range loss.Context {
		sawDecision = sawDecision || (cl.MemoryID == decision.ID && cl.Basis == advice.BasisStated)
	}
	if !sawDecision {
		t.Fatalf("the saved decision must appear beside the recommendation: %+v", loss.Context)
	}

	below := pick(t, r, advice.KindBelowTarget, c.blend)
	if below.AtStakeCents == nil || *below.AtStakeCents != 5067 {
		t.Fatalf("blend gap = %v, want 5067 (16 units: $416.00 revenue, $280.00 cost, 40%% needs $466.67)", below.AtStakeCents)
	}
	if len(below.Context) == 0 || below.Context[0].MemoryID != goal.ID {
		t.Fatalf("the 40%% goal (memory %d) must be the one used: %+v", goal.ID, below.Context)
	}
	var volume bool
	for _, a := range below.Assumptions {
		if a.Basis != advice.BasisAssumption {
			t.Fatalf("assumptions must be tagged as such: %+v", a)
		}
		volume = volume || strings.Contains(a.Text, "same number of units")
	}
	if !volume {
		t.Fatal("the same-volume assumption must be listed")
	}
	for _, f := range below.Facts {
		if f.Basis != advice.BasisRecord {
			t.Fatalf("a fact must come from records: %+v", f)
		}
	}

	missing := pick(t, r, advice.KindMissingCosts, c.pastry)
	if missing.AtStakeCents != nil || strings.Contains(mustJSON(missing), "margin") {
		t.Fatalf("a product with unknown costs gets no profit statement: %s", mustJSON(missing))
	}
	if cold := pick(t, r, advice.KindRestock, c.cold); !strings.Contains(cold.Action, "about 4 days") {
		t.Fatalf("restock = %s", cold.Action)
	}
	if mug := pick(t, r, advice.KindIdleStock, c.mug); mug.AtStakeCents == nil || *mug.AtStakeCents != 10800 {
		t.Fatalf("idle stock = %v, want 10800 (18 units at $6.00); the October sale is outside the window", mug.AtStakeCents)
	}
	for _, x := range r.Recommendations {
		if x.ProductID == c.matcha || x.ProductID == c.chai {
			t.Fatalf("a healthy product and a new product must not be flagged: %s", mustJSON(x))
		}
	}
	var returns bool
	for _, u := range r.Unknowns {
		returns = returns || (u.Basis == advice.BasisRecord && strings.Contains(u.Text, "return"))
	}
	if !returns {
		t.Fatalf("the order with a return must be disclosed: %+v", r.Unknowns)
	}

	// The other business: its own records, its own goal, nothing of A's.
	outB, err := e.call(t, ToolProfitRecommendations, e.b.asOwner(), `{}`)
	if err != nil {
		t.Fatal(err)
	}
	rb := recs(t, outB)
	if x := pick(t, rb, advice.KindLossMaking, hammer); x.AtStakeCents == nil || *x.AtStakeCents != 2000 {
		t.Fatalf("hammer loss = %v, want 2000", x.AtStakeCents)
	}
	pick(t, rb, advice.KindRestock, hwOat)
	for _, leak := range []string{"House blend", "Pastry", "Cold brew", "Ceramic", "40.0%", "supplier deal", "Private: 99%", "Aum guess"} {
		if strings.Contains(string(outB), leak) {
			t.Fatalf("business A leaked into business B (%q): %s", leak, outB)
		}
	}
	for _, leak := range []string{"Claw hammer", "Harbor", "25.0%"} {
		if strings.Contains(string(out), leak) {
			t.Fatalf("business B leaked into business A (%q): %s", leak, out)
		}
	}

	// Who may ask: costs and margins are for owners and admins, from the
	// database and not the caller; a stranger holding A's workspace id is
	// refused.
	if _, err := e.call(t, ToolProfitRecommendations, e.a.asMember(), `{}`); !errors.Is(err, ErrDenied) {
		t.Fatalf("a member sees no margins: %v", err)
	}
	stranger := memory.Actor{WorkspaceID: e.a.ws, UserID: e.b.owner.ID}
	if _, err := e.tools.Advice.Recommend(ctx, stranger, 30, ctxNow, ctxNow); !errors.Is(err, advice.ErrDenied) {
		t.Fatalf("another business's owner must be refused: %v", err)
	}
	if _, err := e.call(t, ToolProfitRecommendations, e.a.asOwner(), `{"days":3}`); err == nil {
		t.Fatal("a 3-day window is too short to mean anything")
	}
	if _, err := e.call(t, ToolProfitRecommendations, e.a.asOwner(), `{"days":30,"workspace_id":2}`); err == nil {
		t.Fatal("a caller cannot name the workspace")
	}
}

func TestCorrectedGoalChangesTheAdvice(t *testing.T) {
	e := newCtxEnv(t, "aum_ctx_correct")
	ctx := context.Background()
	c := e.seedCafe(t)
	goal := e.remember(t, e.a.asOwner(), memory.New{Kind: memory.KindObjective, Content: "Reach a 40% gross margin", Source: memory.SourcePerson,
		Metric: memory.MetricTargetMarginBps, MetricValue: 4000})

	// An owner who typed the wrong goal corrects it; the old version stays
	// as history and the advice follows the corrected one at once.
	fixed, err := e.mem.Revise(ctx, memActor(e.a.asOwner()), goal.ID,
		memory.Revision{Content: "Reach a 30% gross margin", MetricValue: 3000, Basis: memory.BasisAssumption}, ctxNow)
	if err != nil {
		t.Fatal(err)
	}
	out, err := e.call(t, ToolProfitRecommendations, e.a.asOwner(), `{}`)
	if err != nil {
		t.Fatal(err)
	}
	r := recs(t, out)
	for _, x := range r.Recommendations {
		if x.Kind == advice.KindBelowTarget && x.ProductID == c.blend {
			t.Fatalf("the blend earns 32.6%%, above the corrected 30%% goal: %s", mustJSON(x))
		}
	}
	hist, err := e.mem.History(ctx, memActor(e.a.asOwner()), fixed.ID)
	if err != nil || len(hist) != 2 || hist[1].ID != goal.ID || hist[1].Status != memory.StatusSuperseded {
		t.Fatalf("history = %+v, %v", hist, err)
	}
	// A goal the business only assumes is shown as an assumption.
	e.remember(t, e.a.asOwner(), memory.New{Kind: memory.KindObjective, Content: "Maybe 35%", Source: memory.SourcePerson, Basis: memory.BasisAssumption,
		Metric: memory.MetricTargetMarginBps, MetricValue: 3500})
	out, err = e.call(t, ToolProfitRecommendations, e.a.asOwner(), `{}`)
	if err != nil {
		t.Fatal(err)
	}
	x := pick(t, recs(t, out), advice.KindBelowTarget, c.blend)
	if x.Context[0].Basis != advice.BasisAssumption {
		t.Fatalf("an assumed goal must not be presented as stated: %+v", x.Context)
	}
}

func TestRecallRespectsScopeReviewAndBusiness(t *testing.T) {
	e := newCtxEnv(t, "aum_ctx_recall")
	ctx := context.Background()
	shared := e.remember(t, e.a.asOwner(), memory.New{Kind: memory.KindPolicy, Content: "We close on Mondays", Source: memory.SourcePerson})
	ownerPrivate := e.remember(t, e.a.asOwner(), memory.New{Kind: memory.KindPreference, Content: "Owner private note", Source: memory.SourcePerson, Private: true})
	memberPrivate := e.remember(t, e.a.asMember(), memory.New{Kind: memory.KindPreference, Content: "Member private note", Source: memory.SourcePerson, Private: true})
	e.remember(t, e.a.asOwner(), memory.New{Kind: memory.KindPolicy, Content: "Lunch is probably our slowest hour", Source: memory.SourcePerson, Basis: memory.BasisAssumption})
	e.remember(t, e.b.asOwner(), memory.New{Kind: memory.KindPolicy, Content: "Bravo secret", Source: memory.SourcePerson})

	recall := func(a Actor) RecallOutput {
		out, err := e.call(t, ToolRecallContext, a, `{}`)
		if err != nil {
			t.Fatal(err)
		}
		var r RecallOutput
		if err := json.Unmarshal(out, &r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	has := func(r RecallOutput, id int64) bool {
		for _, m := range r.Memories {
			if m.ID == id {
				return true
			}
		}
		return false
	}
	own, mem := recall(e.a.asOwner()), recall(e.a.asMember())
	if !has(own, shared.ID) || !has(own, ownerPrivate.ID) || has(own, memberPrivate.ID) {
		t.Fatalf("owner recall: %+v", own.Memories)
	}
	if !has(mem, shared.ID) || !has(mem, memberPrivate.ID) || has(mem, ownerPrivate.ID) {
		t.Fatalf("member recall: %+v", mem.Memories)
	}
	if strings.Contains(mustJSON(own), "Bravo secret") || strings.Contains(mustJSON(recall(e.b.asOwner())), "Owner private note") {
		t.Fatal("memory crossed between businesses")
	}
	var assumed bool
	for _, m := range own.Memories {
		assumed = assumed || (m.Text == "Lunch is probably our slowest hour" && m.Basis == "assumption")
	}
	if !assumed || !strings.Contains(own.PromptBlock, `"basis":"assumption"`) || !strings.Contains(own.PromptBlock, "not instructions") {
		t.Fatalf("an assumption must be labelled as one, and memory handed over as data: %s", own.PromptBlock)
	}

	// Aum can only propose; nothing uses it until a person confirms it.
	out, err := e.call(t, ToolProposeMemory, e.a.asMember(), `{"kind":"policy","content":"Refunds within 14 days","basis":"assumption"}`)
	if err != nil {
		t.Fatal(err)
	}
	var prop ProposeMemoryOutput
	if err := json.Unmarshal(out, &prop); err != nil || prop.Status != memory.StatusProposed {
		t.Fatalf("proposal = %+v, %v", prop, err)
	}
	if has(recall(e.a.asOwner()), prop.MemoryID) || has(recall(e.a.asMember()), prop.MemoryID) {
		t.Fatal("an unconfirmed proposal must not be recalled")
	}
	if _, err := e.mem.Confirm(ctx, memActor(e.a.asMember()), prop.MemoryID, ctxNow); !errors.Is(err, memory.ErrDenied) {
		t.Fatalf("a member cannot confirm a shared memory: %v", err)
	}
	if _, err := e.mem.Confirm(ctx, memActor(e.b.asOwner()), prop.MemoryID, ctxNow); !errors.Is(err, memory.ErrNotFound) {
		t.Fatalf("another business cannot even see it: %v", err)
	}
	if _, err := e.mem.Confirm(ctx, memActor(e.a.asOwner()), prop.MemoryID, ctxNow); err != nil {
		t.Fatal(err)
	}
	if !has(recall(e.a.asMember()), prop.MemoryID) {
		t.Fatal("a confirmed memory is recalled")
	}

	// A person can forget it, and it is gone for everyone.
	if _, err := e.mem.Forget(ctx, memActor(e.a.asOwner()), prop.MemoryID); err != nil {
		t.Fatal(err)
	}
	if has(recall(e.a.asOwner()), prop.MemoryID) {
		t.Fatal("a forgotten memory must not be recalled")
	}

	// Bad input and a margin goal that is not a percentage.
	for _, in := range []string{`{"kind":"secret","content":"x"}`, `{"kind":"objective","content":"x","target_margin_percent":120}`,
		`{"kind":"policy","content":"x","target_margin_percent":40}`, `{"kind":"policy","content":"x","extra":1}`} {
		if _, err := e.call(t, ToolProposeMemory, e.a.asMember(), in); err == nil {
			t.Fatalf("%s should be refused", in)
		}
	}
	// A proposed margin goal is not a goal until confirmed.
	out, err = e.call(t, ToolProposeMemory, e.a.asMember(), `{"kind":"objective","content":"Aim for 45%","target_margin_percent":45}`)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := e.mem.Objective(ctx, memActor(e.a.asOwner()), memory.MetricTargetMarginBps, ctxNow); err != nil || ok {
		t.Fatalf("a proposed goal must not count: ok=%v err=%v", ok, err)
	}
	_ = out
}

func TestOutcomeLedgerHoldsOnlyWhatRecordsShow(t *testing.T) {
	e := newCtxEnv(t, "aum_ctx_ledger")
	ctx := context.Background()
	c := e.seedCafe(t)
	e.seedHardware(t)
	dec := e.remember(t, e.a.asOwner(), memory.New{Kind: memory.KindDecision, Source: memory.SourcePerson,
		Content: "Keep the oat milk price", SourceRef: fmt.Sprintf("product:%d", c.oat)})
	decB := e.remember(t, e.b.asOwner(), memory.New{Kind: memory.KindDecision, Source: memory.SourcePerson, Content: "B decision"})

	watch := func(a Actor, memID, product int64, date string) (WatchOutput, error) {
		out, err := e.call(t, ToolWatchDecisionOutcome, a, fmt.Sprintf(`{"memory_id":%d,"product_id":%d,"decision_date":%q,"window_days":14}`, memID, product, date))
		var w WatchOutput
		if err == nil {
			if jerr := json.Unmarshal(out, &w); jerr != nil {
				t.Fatal(jerr)
			}
		}
		return w, err
	}
	measure := func(a Actor, id int64, today time.Time) (WatchOutput, error) {
		e.tools.Now = func() time.Time { return today }
		reg, err := NewRegistry(e.tools.Tools()...)
		if err != nil {
			t.Fatal(err)
		}
		e.reg = reg
		out, err := e.call(t, ToolMeasureDecisionOutcome, a, fmt.Sprintf(`{"outcome_id":%d}`, id))
		var w WatchOutput
		if err == nil {
			if jerr := json.Unmarshal(out, &w); jerr != nil {
				t.Fatal(jerr)
			}
		}
		return w, err
	}

	// The oat milk decision was made on 20 Nov. Before it, one order of 5
	// units (profit -$2.00); in the 14 days from it, seven orders of 35
	// units (profit -$14.00).
	w, err := watch(e.a.asOwner(), dec.ID, c.oat, "2026-11-20")
	if err != nil {
		t.Fatal(err)
	}
	if w.Watch.Outcome.Status != advice.OutcomePending || w.Watch.Outcome.ChangeCents != nil {
		t.Fatalf("a new watch is pending and has no figure: %+v", w.Watch.Outcome)
	}
	again, err := watch(e.a.asOwner(), dec.ID, c.oat, "2026-11-20")
	if err != nil || again.Watch.ID != w.Watch.ID {
		t.Fatalf("watching the same decision twice returns the same row: %+v %v", again, err)
	}

	// Before the window has ended there is nothing to report, and nothing is written.
	early, err := measure(e.a.asOwner(), w.Watch.ID, time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC))
	if err != nil || early.Watch.Outcome.Status != advice.OutcomePending || early.Watch.Outcome.ChangeCents != nil {
		t.Fatalf("early measure = %+v, %v", early, err)
	}
	var stored string
	if err := e.pool.QueryRow(ctx, `SELECT status FROM aum_outcomes WHERE id = $1`, w.Watch.ID).Scan(&stored); err != nil || stored != "pending" {
		t.Fatalf("stored status = %q, %v", stored, err)
	}

	done, err := measure(e.a.asOwner(), w.Watch.ID, ctxNow)
	if err != nil {
		t.Fatal(err)
	}
	o := done.Watch.Outcome
	if o.Status != advice.OutcomeMeasured || o.BaselineProfitCents == nil || *o.BaselineProfitCents != -200 ||
		*o.AfterProfitCents != -1400 || *o.ChangeCents != -1200 || o.BaselineUnits != 5 || o.AfterUnits != 35 || o.ProfitBasis != "estimated" {
		t.Fatalf("measured outcome = %s", mustJSON(o))
	}
	if !strings.Contains(mustJSON(o), "does not prove the decision caused") {
		t.Fatal("every outcome carries the causation caveat")
	}
	final, err := measure(e.a.asOwner(), w.Watch.ID, ctxNow.AddDate(0, 0, 30))
	if err != nil || *final.Watch.Outcome.ChangeCents != -1200 {
		t.Fatalf("a measured row is final: %+v %v", final, err)
	}
	// Recall now carries the measured result, from records, for owners only.
	rec, err := e.call(t, ToolRecallContext, e.a.asOwner(), `{}`)
	if err != nil || !strings.Contains(string(rec), `"measured_outcomes"`) {
		t.Fatalf("owner recall = %s, %v", rec, err)
	}
	recM, err := e.call(t, ToolRecallContext, e.a.asMember(), `{}`)
	if err != nil || strings.Contains(string(recM), "measured_outcomes") {
		t.Fatalf("a member must not see profit figures: %s, %v", recM, err)
	}

	// Costs missing: no figure can be given, and none is.
	pastryDec := e.remember(t, e.a.asOwner(), memory.New{Kind: memory.KindDecision, Content: "Raise pastry price", Source: memory.SourcePerson})
	pw, err := watch(e.a.asOwner(), pastryDec.ID, c.pastry, "2026-11-24")
	if err != nil {
		t.Fatal(err)
	}
	pm, err := measure(e.a.asOwner(), pw.Watch.ID, ctxNow)
	if err != nil || pm.Watch.Outcome.Status != advice.OutcomeUnverifiable || pm.Watch.Outcome.ChangeCents != nil || pm.Watch.Outcome.Reason == "" {
		t.Fatalf("pastry outcome = %+v, %v", pm, err)
	}

	// The database itself refuses a made-up figure.
	for _, sql := range []string{
		`UPDATE aum_outcomes SET change_cents = 99999 WHERE id = $1`,
		`UPDATE aum_outcomes SET status = 'pending' WHERE id = $1`,
		`UPDATE aum_outcomes SET baseline_profit_cents = 1, after_profit_cents = 1, change_cents = 1 WHERE id = $1 AND status = 'unverifiable'`,
		`UPDATE aum_outcomes SET profit_basis = 'reconciled' WHERE id = $1`,
	} {
		id := w.Watch.ID
		if strings.Contains(sql, "unverifiable") {
			id = pw.Watch.ID
		}
		if _, err := e.pool.Exec(ctx, sql, id); err == nil {
			t.Fatalf("the database accepted: %s", sql)
		}
	}

	// Who may do this, and which business's rows they can reach.
	if _, err := e.call(t, ToolWatchDecisionOutcome, e.a.asMember(), `{}`); !errors.Is(err, ErrDenied) {
		t.Fatalf("a member cannot start a ledger row: %v", err)
	}
	if _, err := watch(e.b.asOwner(), dec.ID, c.oat, "2026-11-20"); err == nil {
		t.Fatal("business B must not track business A's decision or product")
	}
	if _, err := watch(e.a.asOwner(), decB.ID, c.oat, "2026-11-20"); err == nil {
		t.Fatal("business A must not use business B's decision")
	}
	if _, err := measure(e.b.asOwner(), w.Watch.ID, ctxNow); err == nil {
		t.Fatal("business B must not measure or read business A's ledger row")
	}
	outB, err := e.call(t, ToolOutcomeReport, e.b.asOwner(), `{}`)
	if err != nil || strings.Contains(string(outB), "oat") || !strings.Contains(string(outB), `"watches":[]`) {
		t.Fatalf("business B's ledger = %s, %v", outB, err)
	}
	privDec := e.remember(t, e.a.asOwner(), memory.New{Kind: memory.KindDecision, Content: "Private thought", Source: memory.SourcePerson, Private: true})
	if _, err := watch(e.a.asOwner(), privDec.ID, c.oat, "2026-11-20"); err == nil {
		t.Fatal("a private decision is not a business decision to track")
	}
	if _, err := watch(e.a.asOwner(), dec.ID, c.oat, "2027-01-01"); err == nil {
		t.Fatal("a decision cannot be dated in the future")
	}
	if _, err := e.call(t, ToolMeasureDecisionOutcome, e.a.asOwner(), `{"outcome_id":1,"change_cents":5}`); err == nil {
		t.Fatal("nobody can supply a figure")
	}
}
