package shopifyorders

import (
	"regexp"
	"slices"
	"strings"
)

// Customer is one of the business's own customers, for matching.
type Customer struct {
	ID                          int
	Name, Company, Email, Phone string
}

// Product is one of the business's own products, for matching.
type Product struct {
	ID       int
	Names    []string // its name, and its name with the variant
	Codes    []string // SKU and barcodes
	Inactive bool
}

// Match is what was found. ID is 0 when it isn't certain; Like are then the
// records it could be, for the owner to choose from.
type Match struct {
	ID   int
	By   string // "email", "phone", "company", "name", "SKU", "barcode"
	Like []int
}

type index map[string][]int

func (x index) add(k string, id int) {
	if k != "" && !slices.Contains(x[k], id) {
		x[k] = append(x[k], id)
	}
}

// Customers finds the customer an order is for.
type Customers struct{ email, phone, company, name index }

var legalForm = regexp.MustCompile(` (llc|l l c|inc|incorporated|corp|corporation|ltd|limited|co)$`)

// companyKey is a business's name without LLC, Inc and the like.
func companyKey(s string) string { return legalForm.ReplaceAllString(key(s), "") }

func phoneKey(s string) string {
	var b strings.Builder
	for _, c := range s {
		if c >= '0' && c <= '9' {
			b.WriteRune(c)
		}
	}
	d := b.String()
	if len(d) < 7 {
		return ""
	}
	if len(d) == 11 && d[0] == '1' {
		return d[1:]
	}
	return d
}

func NewCustomers(list []Customer) *Customers {
	c := &Customers{index{}, index{}, index{}, index{}}
	for _, x := range list {
		c.email.add(strings.ToLower(strings.TrimSpace(x.Email)), x.ID)
		c.phone.add(phoneKey(x.Phone), x.ID)
		c.company.add(companyKey(x.Company), x.ID)
		c.name.add(key(x.Name), x.ID)
	}
	return c
}

// Find matches by email, phone, company and name. When two of them lead to
// different customers, or one leads to several, nothing is chosen: a wrong
// customer on an order is worse than a question.
func (c *Customers) Find(o Order) Match {
	type hit struct {
		by  string
		ids []int
	}
	var hits []hit
	look := func(by string, ids []int) {
		if len(ids) > 0 {
			hits = append(hits, hit{by, ids})
		}
	}
	look("email", c.email[o.Email])
	look("phone", c.phone[phoneKey(o.Phone)])
	company := c.company[companyKey(o.Company)]
	if o.Company == "" {
		// The business may be written as the customer's name, or the reverse.
		company = c.company[companyKey(o.Name)]
	} else if len(company) == 0 {
		company = c.name[key(o.Company)]
	}
	look("company", company)
	names := c.name[key(o.Name)]
	if o.Company != "" && len(names) > 0 {
		// Two shops can each have a Sam: a name alone isn't the same person
		// when the order names a business that isn't on file.
		if len(hits) == 0 {
			return Match{Like: names}
		}
	}
	look("name", names)
	if len(hits) == 0 {
		return Match{}
	}
	// Narrow a company with several contacts by the contact's name, and so on.
	both := hits[0].ids
	for _, h := range hits[1:] {
		both = slices.DeleteFunc(slices.Clone(both), func(id int) bool { return !slices.Contains(h.ids, id) })
	}
	if len(both) == 1 {
		return Match{ID: both[0], By: hits[0].by}
	}
	// A name shared with somebody else doesn't outweigh an email, a phone
	// number or a business that agree with each other.
	if last := len(hits) - 1; last > 0 && hits[last].by == "name" {
		strong := hits[0].ids
		for _, h := range hits[1:last] {
			strong = slices.DeleteFunc(slices.Clone(strong), func(id int) bool { return !slices.Contains(h.ids, id) })
		}
		if len(strong) == 1 {
			return Match{ID: strong[0], By: hits[0].by}
		}
	}
	var like []int
	for _, h := range hits {
		for _, id := range h.ids {
			if !slices.Contains(like, id) {
				like = append(like, id)
			}
		}
	}
	return Match{Like: like}
}

// CustomerKey tells the customers of a file apart, so one choice covers all
// of a customer's orders.
func CustomerKey(o Order) string {
	if o.Email != "" {
		return "e:" + o.Email
	}
	k := companyKey(o.Company) + "|" + key(o.Name)
	if k == "|" {
		return ""
	}
	return "n:" + k + "|" + phoneKey(o.Phone)
}

// Products finds the product of an order's line.
type Products struct {
	code, name index
	inactive   map[int]bool
	words      map[int][]string
	order      []int
}

func NewProducts(list []Product) *Products {
	p := &Products{index{}, index{}, map[int]bool{}, map[int][]string{}, nil}
	for _, x := range list {
		p.inactive[x.ID] = x.Inactive
		p.order = append(p.order, x.ID)
		for _, c := range x.Codes {
			p.code.add(strings.ToLower(strings.TrimSpace(c)), x.ID)
		}
		for _, n := range x.Names {
			p.name.add(key(n), x.ID)
			p.words[x.ID] = append(p.words[x.ID], strings.Fields(key(n))...)
		}
	}
	return p
}

// one is the single product of ids, taking one still on sale before others.
func (p *Products) one(ids []int) int {
	if active := slices.DeleteFunc(slices.Clone(ids), func(id int) bool { return p.inactive[id] }); len(active) > 0 {
		ids = active
	}
	if len(ids) == 1 {
		return ids[0]
	}
	return 0
}

// Find matches by SKU, then barcode, then the exact name.
func (p *Products) Find(l Line) Match {
	var like []int
	for _, t := range []struct {
		by  string
		ids []int
	}{{"SKU", p.code[strings.ToLower(l.SKU)]}, {"barcode", p.code[strings.ToLower(l.Barcode)]}, {"name", p.name[key(l.Name)]}} {
		if len(t.ids) == 0 {
			continue
		}
		if id := p.one(t.ids); id != 0 {
			return Match{ID: id, By: t.by}
		}
		like = append(like, t.ids...)
	}
	if like == nil {
		like = p.near(l.Name)
	}
	return Match{Like: like}
}

// Named finds the product the owner typed: a code, or its exact name.
func (p *Products) Named(s string) int {
	if id := p.one(p.code[strings.ToLower(strings.TrimSpace(s))]); id != 0 {
		return id
	}
	return p.one(p.name[key(s)])
}

// Named finds the customer the owner typed: an email, phone number, business
// or name that only one customer has.
func (c *Customers) Named(s string) int {
	for _, ids := range [][]int{c.email[strings.ToLower(strings.TrimSpace(s))], c.phone[phoneKey(s)], c.company[companyKey(s)], c.name[key(s)]} {
		if len(ids) == 1 {
			return ids[0]
		}
	}
	return 0
}

// near are up to five products that share most of the words of name.
func (p *Products) near(name string) []int {
	want := strings.Fields(key(name))
	if len(want) == 0 {
		return nil
	}
	type score struct{ id, n int }
	var best []score
	for _, id := range p.order {
		if p.inactive[id] {
			continue
		}
		n := 0
		for _, w := range want {
			if slices.Contains(p.words[id], w) {
				n++
			}
		}
		if n*3 >= len(want)*2 {
			best = append(best, score{id, n})
		}
	}
	slices.SortStableFunc(best, func(a, b score) int { return b.n - a.n })
	var out []int
	for _, s := range best[:min(len(best), 5)] {
		out = append(out, s.id)
	}
	return out
}

// ProductKey tells the products of a file apart, so one choice covers every
// line with the product.
func ProductKey(l Line) string {
	if l.SKU != "" {
		return "s:" + strings.ToLower(l.SKU) + "|" + key(l.Name)
	}
	return "n:" + key(l.Name) + "|" + strings.ToLower(l.Barcode)
}
