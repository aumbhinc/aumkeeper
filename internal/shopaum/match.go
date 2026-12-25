package shopaum

import (
	"slices"
	"sort"
	"strings"
)

// Product is one published product of the store being asked about.
type Product struct {
	ID                             int
	Name, Variant, Brand, Category string
	// Ready is whether a cart takes it now.
	Ready bool
}

// Catalog is a store's published products, ready to search.
type Catalog struct {
	items []item
	byID  map[int]int
	known map[string]bool // every word used in the catalog
	// ands are the words a name joins with "and" ("mac", "cheese"); counts
	// are a number in a name and the word after it ("3", "musketeer").
	ands, counts map[[2]string]bool
	limited      func(Product) bool
}

type item struct {
	Product
	name  []string // words of the name and variant, in order
	about map[string]bool
}

// NewCatalog prepares products for searching. limited, when set, names those
// for adults only, which are never suggested in place of something else.
func NewCatalog(products []Product, limited func(Product) bool) *Catalog {
	c := &Catalog{limited: limited, byID: make(map[int]int, len(products)), known: map[string]bool{},
		ands: map[[2]string]bool{}, counts: map[[2]string]bool{}}
	for _, p := range products {
		it := item{Product: p, name: words(p.Name + " " + p.Variant), about: map[string]bool{}}
		for _, w := range words(p.Brand + " " + p.Category) {
			it.about[w] = true
			c.known[w] = true
		}
		for i, w := range it.name {
			c.known[w] = true
			if i > 0 && isNumber(it.name[i-1]) {
				c.counts[[2]string{it.name[i-1], w}] = true
			}
		}
		for i, raw := 1, split(p.Name); i+1 < len(raw); i++ {
			if raw[i] == "and" {
				c.ands[[2]string{singular(raw[i-1]), singular(raw[i+1])}] = true
			}
		}
		c.byID[p.ID] = len(c.items)
		c.items = append(c.items, it)
	}
	return c
}

// Product finds one by ID.
func (c *Catalog) Product(id int) (Product, bool) {
	i, ok := c.byID[id]
	if !ok {
		return Product{}, false
	}
	return c.items[i].Product, true
}

// match is how well one product fits a request.
type match struct {
	it      *item
	full    bool // every word and size asked for is there
	named   int  // words found in the name
	extras  int  // words of the name nobody asked for ("vanilla", "zero")
	typos   int
	about   int // words found only in the brand or category
	plain   int // "classic" on one side only
	missing int
}

func (c *Catalog) match(want []string, it *item) match {
	m := match{it: it}
	used := make([]bool, len(it.name))
	take := func(ok func(string) bool) bool {
		for i, w := range it.name {
			if !used[i] && ok(w) {
				used[i] = true
				return true
			}
		}
		return false
	}
	for i := 0; i < len(want); i++ {
		w := want[i]
		if n, u := cutMeasure(w); n != "" {
			ok := take(func(p string) bool { return p == w }) || take(func(p string) bool {
				pn, pu := cutMeasure(p)
				return pn == n && (pu == "" || u == "")
			})
			if !ok {
				m.missing++
			}
			continue
		}
		if take(func(p string) bool { return p == w }) {
			m.named++
			continue
		}
		// "pop tart" and "poptart".
		if i+1 < len(want) && take(func(p string) bool { return p == w+want[i+1] }) {
			m.named += 2
			i++
			continue
		}
		joined := false
		for j := 0; j+1 < len(it.name); j++ {
			if !used[j] && !used[j+1] && it.name[j]+it.name[j+1] == w {
				used[j], used[j+1], joined = true, true, true
				break
			}
		}
		if joined {
			m.named++
			continue
		}
		if soft[w] {
			m.plain++
			continue
		}
		if it.about[w] {
			m.about++
			continue
		}
		// A word the store uses is not a misspelling of another.
		if !c.known[w] && take(func(p string) bool { return near(p, w) }) {
			m.named++
			m.typos++
			continue
		}
		m.missing++
	}
	sized := slices.ContainsFunc(want, isMeasure)
	for i, w := range it.name {
		if used[i] || it.about[w] {
			continue
		}
		if n, u := cutMeasure(w); n != "" {
			// Asked for "coke 12oz": "Coke 12oz 12 pack" is something else.
			if sized && u != "" {
				m.extras++
			}
			continue
		}
		if soft[w] {
			m.plain++
			continue
		}
		m.extras++
	}
	m.full = m.missing == 0 && m.named+m.about > 0
	return m
}

func (m match) less(o match) bool {
	for _, d := range []int{m.missing - o.missing, m.typos - o.typos, m.extras - o.extras, m.about - o.about, m.plain - o.plain} {
		if d != 0 {
			return d < 0
		}
	}
	if m.it.Ready != o.it.Ready {
		return m.it.Ready
	}
	if a, b := strings.ToLower(m.it.Name), strings.ToLower(o.it.Name); a != b {
		return a < b
	}
	return m.it.ID < o.it.ID
}

// ties reports whether the words alone can't tell the two apart. "Classic"
// settles it only between two of the same size.
func (m match) ties(o match) bool {
	return m.typos == o.typos && m.extras == o.extras && m.about == o.about &&
		(m.plain == o.plain || !slices.Equal(sizes(m.it.name), sizes(o.it.name)))
}

func sizes(name []string) []string {
	var out []string
	for _, w := range name {
		if n, _ := cutMeasure(w); n != "" {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return out
}

// found is the answer for one thing asked for.
type found struct {
	pick int   // the product meant, 0 when that isn't clear
	all  []int // every product that fits, best first
}

// find looks for want. among limits it to some products; nil is all.
func (c *Catalog) find(want []string, among []int) found {
	var out found
	want = want[:min(maxWords, len(want))]
	if !hasWord(want) {
		return out
	}
	var full []match
	for i := range c.items {
		if among != nil && !slices.Contains(among, c.items[i].ID) {
			continue
		}
		if m := c.match(want, &c.items[i]); m.full {
			full = append(full, m)
		}
	}
	if len(full) == 0 {
		return out
	}
	sort.Slice(full, func(i, j int) bool { return full[i].less(full[j]) })
	for _, m := range full {
		out.all = append(out.all, m.it.ID)
	}
	best := full[0]
	tied, ready, theReady := 0, 0, 0
	for _, m := range full {
		if m.ties(best) {
			tied++
			if m.it.Ready {
				ready++
				theReady = m.it.ID
			}
		}
	}
	// Sure enough to act on: nothing in the name was left unsaid, or it is
	// the only thing here that two or more of the words fit. A lone "milk"
	// must not put Milk Duds in a cart.
	sure := best.named > 0 && (best.extras == 0 || (len(full) == 1 && best.typos == 0 && len(want) > 1 && best.named > 1))
	switch {
	case !sure:
	case tied == 1:
		out.pick = best.it.ID
	case ready == 1:
		out.pick = theReady // the only one of them a customer can have
	}
	return out
}

// hasWord reports a word that isn't a size or a number: "20oz" alone names
// no product.
func hasWord(want []string) bool {
	for _, w := range want {
		if n, _ := cutMeasure(w); n == "" {
			return true
		}
	}
	return false
}

// alternatives are products a cart takes now that are like the one asked
// for: sharing a word of its name, or else its category.
func (c *Catalog) alternatives(want []string, like int, limit int) []int {
	type scored struct {
		m     match
		score int
	}
	want = want[:min(maxWords, len(want))]
	category := ""
	if i, ok := c.byID[like]; ok {
		category = c.items[i].Category
		want = append(slices.Clone(want), c.items[i].name...)
	}
	var list []scored
	for i := range c.items {
		it := &c.items[i]
		if !it.Ready || it.ID == like {
			continue
		}
		m := c.match(want, it)
		s := 4 * m.named
		if category != "" && it.Category == category {
			s += 3
		}
		if s == 0 {
			continue
		}
		list = append(list, scored{m, s})
	}
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].score != list[j].score {
			return list[i].score > list[j].score
		}
		return list[i].m.less(list[j].m)
	})
	var out []int
	for _, s := range list {
		if len(out) == limit {
			break
		}
		if c.limited == nil || !c.limited(s.m.it.Product) {
			out = append(out, s.m.it.ID)
		}
	}
	return out
}
