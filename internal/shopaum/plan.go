package shopaum

import (
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Limits on one request. A cart takes up to 100 of an item.
const (
	MaxText  = 500
	maxItems = 12
	maxWords = 12 // of one product's name
	maxShown = 6
	maxEach  = 100
)

// Kind is what a request is about.
type Kind string

const (
	Help     Kind = "help"     // hello, or not understood: say what can be asked
	HowTo    Kind = "howto"    // how ordering and pickup work
	Pay      Kind = "pay"      // when and how to pay
	Hours    Kind = "hours"    // when pickup is open
	Where    Kind = "where"    // the pickup address
	Status   Kind = "status"   // an order already placed
	Cart     Kind = "cart"     // show the cart
	Checkout Kind = "checkout" // go to the checkout page; never places an order
	Empty    Kind = "empty"    // take everything out of the cart
	Dismiss  Kind = "dismiss"  // "no thanks"
	Refusal  Kind = "refusal"  // "don't add coke": nothing is changed
	OneByOne Kind = "onebyone" // several things that don't go together
	Items    Kind = "items"    // find or change products: see Plan.Items
)

// Verb is what to do with one item.
type Verb string

const (
	Find   Verb = "find"
	Add    Verb = "add"    // Quantity more
	Set    Verb = "set"    // exactly Quantity
	Remove Verb = "remove" // Quantity fewer, or all of it when 0
)

// Item is one product asked for.
type Item struct {
	Verb     Verb
	Asked    string // the customer's words for it, for the reply
	Quantity int    // never more than maxEach+1, which no cart takes
	NoCount  bool   // zero or less was asked for: ask how many
	Search   string // its words without sizes, for the store's own search
	// Product is the one meant, 0 when it isn't clear or isn't here.
	Product int
	// Choices are products to choose from, best first; More says there
	// were others.
	Choices []int
	More    bool
	// Instead are products that can be ordered in its place.
	Instead []int
}

// Plan is what to do about a request. Nothing has been done yet.
type Plan struct {
	Kind  Kind
	Items []Item
	// With Items: take everything out of the cart first, or go to checkout
	// after.
	Empty, Checkout bool
}

// Talk is what the page remembers of the conversation: the choices Aum last
// offered, how many of them were wanted, and the last product talked about.
// It comes from the visitor's browser, so IDs not in the catalog are ignored.
type Talk struct {
	Shown    []int
	Quantity int
	Verb     Verb
	Last     int
}

var (
	punct    = strings.NewReplacer("’", "'", "‘", "'", "“", " ", "”", " ", "\"", " ", "?", " ", "!", " ", "\t", " ", "\r", "\n")
	spaces   = regexp.MustCompile(` +`)
	lead     = regexp.MustCompile(`^(?:(?:hey|hi|hello|ok|okay|yes|yeah|so|um|and|also|then|now) aum\b|aum\b|(?:hi|hello|hey|please|pls|also|then|just|only)\b|(?:can|could|may|would|will) you(?: please)?\b|(?:can|could|may) (?:i|we)(?: please)?\b|(?:i|we) (?:want|need|would like|wanna) to\b|(?:i|we)'d (?:like|love) to\b|i'm trying to\b|let's\b|let me\b|go ahead and\b)[ ,.:]*`)
	tail     = regexp.MustCompile(`[ ,.]*\b(?:please|pls|thanks|thank you|for me|for pick ?up|right now|today|to go)[ .]*$`)
	toCart   = regexp.MustCompile(`[ ,.]*\b(?:to|in|into|from|out of|off|off of|on) (?:my |the |our )?(?:shopping )?(?:cart|basket|bag|order|list)[ .]*$`)
	reHello  = regexp.MustCompile(`^(?:help|help me|start|good (?:morning|afternoon|evening)|what can you do|who are you)?$`)
	reEmpty  = regexp.MustCompile(`^(?:(?:empty|clear|reset|delete|remove)(?: out)? (?:my |the )?(?:whole |entire )?(?:shopping )?(?:cart|basket)|(?:remove|delete|clear|cancel) (?:everything|all|it all|all of it|all items)|start over)$`)
	reStatus = regexp.MustCompile(`\b(?:where(?:'s| is)|track|status|when(?:'s| is| will)|find|look ?up|check(?: on)?|cancel|change|edit)\b.*\b(?:my|the|an|our) orders?\b|^orders? (?:status|number)|^track\b|\bis my order\b|\b(?:why|never|late|missing|received?)\b.*\bmy orders?\b`)
	reOut    = regexp.MustCompile(`^(?:(?:go to |proceed to |start |ready to )?check ?out|(?:place|submit|complete|finish|send|confirm|finali[sz]e) (?:my |the |this |an )?order|pay now|order now|(?:i'm |i am |we're )?(?:done|finished|all set|ready)(?: shopping| ordering)?(?: to (?:pay|order|check ?out))?|that'?s (?:all|it|everything)(?: for now)?|that is (?:all|it))$`)
	reCart   = regexp.MustCompile(`^(?:(?:what'?s|what is|what do i have|show|see|view|review|open|check|go to)(?: me)?(?: in| on)? (?:my |the )?(?:shopping )?(?:cart|basket|total|subtotal)|(?:my |the )?(?:cart|basket|total|subtotal)|how much (?:is|are) (?:it all|everything|my (?:cart|total|basket|order))|how much do i owe)$`)
	reAsk    = regexp.MustCompile(`^(?:how|when|where|what|which|do|does|can|could|is|are|will|must|should|till|until|why)\b`)
	reHave   = regexp.MustCompile(`^(?:do|does|have|has|did) (?:you|they|the store|y'all)(?: guys)? (?:have|sell|carry|got|stock)\b`)
	rePay    = regexp.MustCompile(`\b(?:pay|payment|payments|paying|credit|debit|cash|apple pay|google pay|ebt|snap benefits|food stamps|charged?)\b`)
	reHours  = regexp.MustCompile(`\b(?:hours|open|opens|close|closes|closed|closing|opening)\b`)
	reWhere  = regexp.MustCompile(`^(?:where(?:'s| is| are| do i)|what(?:'s| is) (?:the|your) address)\b`)
	rePlace  = regexp.MustCompile(`\b(?:you|store|shop|located|location|address|pick ?up|pick it up)\b`)
	reHowTo  = regexp.MustCompile(`^how (?:do|can|does|to|would)\b.*\b(?:order|orders|ordering|work|works|buy|pick ?up|shop)\b|^(?:order|ordering|buy|shop|pick ?up)$`)
	rePickup = regexp.MustCompile(`\bpick(?:ing)? ?(?:it |them )?up\b|\bdeliver(?:y)?\b`)
	reMake   = regexp.MustCompile(`^(?:make|change|set|update) (it|that|them|those|this) (?:to |at )?([a-z0-9]+)(?: instead)?$`)
	reSet    = regexp.MustCompile(`^(?:change|set|update|make) (?:the |my )?(.+?) (?:to|at|quantity to) ([a-z0-9]+)$`)
	reMore   = regexp.MustCompile(`^(?:add |get |give me |i want |i'll take )?(?:(another|one more|1 more)(?: one)?|([a-z0-9]+) more)$`)
	reRemove = regexp.MustCompile(`(?s)^(?:remove|delete|drop|cancel|take (?:off|out|away)|get rid of) +(.+)$`)
	reTake   = regexp.MustCompile(`^take (.+?) (?:out|off|away)$`)
	reAdd    = regexp.MustCompile(`(?s)^(?:add|order|reorder|buy|purchase|get(?: me)?|give me|i want|we want|i'd like|we'd like|i would like|i'd love|i'll (?:have|take|get|do)|i need|we need|put|grab(?: me)?|send me|bring me|pick me up|have|want|need|ordering|throw in) +(.+)$`)
	reFind   = regexp.MustCompile(`(?s)^(?:(?:do|does|have|has|did) (?:you|they|the store|y'all)(?: guys)? (?:have|sell|carry|got|stock)|(?:have )?you got|got|is there|are there|how much (?:is|are|for|does|do|would)|how many|what(?:'s| is| are)(?: the)? (?:price|prices|cost)(?: of| for| on)?|what(?:'s| is)|what (?:kinds?|types?|sorts?|flavors?) of|price(?: of| for| check(?: on)?)?|show(?: me)?|find(?: me)?|search(?: for)?|look(?:ing)? for|i'm looking for|i am looking for|see|browse|take|what|which|is|are|where(?:'s| is| are)) +(.+)$`)
	findEnd  = regexp.MustCompile(` +(?:cost|costs|in stock|available|for sale|do you (?:have|sell|carry)|are there|have you got|sell for|out of stock|sold out)$`)
	reYes    = regexp.MustCompile(`^(?:yes|yeah|yep|yup|sure|ok|okay|correct|right|perfect|sounds good|yes please|(?:yes )?(?:add|order|get|take|i'll take|i want|do)?(?: ?(?:it|that|this|that one|this one|them)))$`)
	reNo     = regexp.MustCompile(`^(?:no|nope|nah|no,? thanks|no,? thank you|never ?mind|forget it|none|none of (?:them|those|these)|neither|stop)$`)
	reNth    = regexp.MustCompile(`^(?:(?:add|order|get|give me|i'll take|i want) the |the )?(?:(?:number|option|#) ?)?([a-z]+|[0-9]{1,2}(?:st|nd|rd|th)?)(?: one| option)?$`)
	reCount  = regexp.MustCompile(`^(?:add|order|get|give me|i'll take|i want) ([a-z0-9]+)(?: of (?:them|those|it))?$`)
	reAll    = regexp.MustCompile(`^(?:all|every|both)(?: of)?(?: the| my)? +`)
	reFrom   = regexp.MustCompile(`\b(?:from|out of|off|off of) (?:my |the |our )?(?:shopping )?(?:cart|basket|bag|order|list)\b`)
	reOff    = regexp.MustCompile(`\b(?:out of|off|off of) (?:my |the |our )?(?:shopping )?(?:cart|basket|bag|order|list)\b`)
	reNot    = regexp.MustCompile(`\b(?:don'?t|do not|doesn'?t|never|can'?t|cannot|won'?t|shouldn'?t|isn'?t|allergic|except)\b`)
	reLeadNo = regexp.MustCompile(`^(?:no|nope|nah)(?:(?: thanks| thank you| rush| worries| problem)?, *| (that'?s (?:all|it)))`)
	reNotQ   = regexp.MustCompile(`^(?:(do|ca|wo|does|could|would)n'?t (you|i|we|they|it)|(is|are)n'?t (it|they|there|the|you))\b`)
	reNoWord = regexp.MustCompile(`\b(?:no|not|without)\b`)
	reMinus  = regexp.MustCompile(`(?:^|\s)[-−][0-9]`)
	reVerbs  = regexp.MustCompile(`(?:,|;|\n| and| then)+ *(?:then )?((?:add|order|buy|remove|delete|cancel|change|make|empty|clear|check ?out)\b)`)
	reTimes  = regexp.MustCompile(`^(.+?)[ ,]+(?:x ?|qty:? ?|quantity:? ?)([0-9]{1,3})$|^(?:qty:? ?|quantity:? ?)?([0-9]{1,3}) ?x (.+)$`)
	reParts  = regexp.MustCompile(`\n+|;|, (?:and |& )?|,$| *• *`)
	reAnd    = regexp.MustCompile(` (?:and|plus|&|along with|as well as) `)
	reLabel  = regexp.MustCompile(`^([a-z' ]+):\s*`)
	bullet   = regexp.MustCompile(`^(?:[-*•]|[0-9]{1,2}[.)]) +`)
)

var numbers = map[string]int{"zero": 0, "one": 1, "two": 2, "three": 3, "four": 4, "five": 5, "six": 6, "seven": 7, "eight": 8, "nine": 9, "ten": 10, "eleven": 11, "twelve": 12, "dozen": 12, "couple": 2}

var nth = map[string]int{"first": 1, "second": 2, "third": 3, "fourth": 4, "fifth": 5, "sixth": 6}

func number(w string) (int, bool) {
	if n, ok := numbers[w]; ok {
		return n, true
	}
	return digits(w)
}

// digits reads a whole number, and any past what a cart takes as one more
// than that.
func digits(w string) (int, bool) {
	if w == "" || strings.Trim(w, "0123456789") != "" {
		return 0, false
	}
	n, err := strconv.Atoi(w)
	if err != nil || n > maxEach {
		n = maxEach + 1
	}
	return n, true
}

// Read decides what a request asks for. inCart is the saved cart, product
// ID to quantity.
func Read(text string, c *Catalog, talk Talk, inCart map[int]int) Plan {
	if rs := []rune(text); len(rs) > MaxText {
		text = string(rs[:MaxText])
	}
	t := reLabel.ReplaceAllString(clean(text), "$1 ") // "I need:" above a list
	if !reNo.MatchString(t) {
		t = reLeadNo.ReplaceAllString(t, "$1") // "no, add skittles"
	}
	// "Don't you have coke" asks the same as "do you have coke".
	if m := reNotQ.FindStringSubmatch(t); m != nil {
		word := map[string]string{"ca": "can", "wo": "will"}[m[1]]
		if word == "" {
			word = m[1] + m[3]
		}
		t = word + " " + m[2] + m[4] + t[len(m[0]):]
	}
	full := t // questions are read before "can I" is taken off
	for {
		s := strings.TrimSpace(tail.ReplaceAllString(lead.ReplaceAllString(t, ""), ""))
		if s == t {
			break
		}
		t = s
	}
	t = strings.Trim(t, " .,:")
	full = strings.Trim(full, " .,:")

	// An answer to what Aum just asked.
	shown := c.keep(talk.Shown)
	if len(shown) > 0 {
		verb, qty := talk.Verb, talk.Quantity
		if verb != Set && verb != Remove {
			verb = Add
		}
		if qty < 0 || qty > maxEach || verb == Add && qty == 0 {
			qty = 1
		}
		choose := func(id int) Plan { return Plan{Kind: Items, Items: []Item{c.settle(verb, qty, id)}} }
		if reNo.MatchString(full) || reNo.MatchString(t) {
			return Plan{Kind: Dismiss}
		}
		if len(shown) == 1 && (reYes.MatchString(full) || reYes.MatchString(t)) {
			return choose(shown[0])
		}
		if m := reNth.FindStringSubmatch(t); m != nil {
			n := nth[m[1]]
			if m[1] == "last" {
				n = len(shown)
			}
			if n == 0 {
				n, _ = strconv.Atoi(strings.TrimRight(m[1], "stndrh"))
			}
			if n == 0 && numbers[m[1]] > 0 && len(shown) > 1 {
				n = numbers[m[1]]
			}
			if n >= 1 && n <= len(shown) {
				return choose(shown[n-1])
			}
		}
		if m := reCount.FindStringSubmatch(t); m != nil {
			if n, ok := number(m[1]); ok && n > 0 {
				if len(shown) > 1 { // how many, but not which
					return Plan{Kind: Items, Items: []Item{{Verb: verb, Quantity: n, Choices: shown}}}
				}
				return Plan{Kind: Items, Items: []Item{c.settle(verb, n, shown[0])}}
			}
		}
		// "the cherry one", "20oz": part of a name among the choices.
		rest := strings.TrimSuffix(strings.TrimPrefix(t, "the "), " one")
		if !reFind.MatchString(t) && !reRemove.MatchString(t) && !reAdd.MatchString(t) {
			if id := c.among(words(rest), shown); id != 0 {
				return choose(id)
			}
		}
	}
	if reNo.MatchString(t) {
		return Plan{Kind: Dismiss}
	}

	// "Add chips and remove the coke": each verb with its own words.
	if cuts := reVerbs.FindAllStringSubmatchIndex(t, maxItems); len(cuts) > 0 {
		var parts []string
		from := 0
		for _, m := range cuts {
			parts, from = append(parts, t[from:m[0]]), m[2]
		}
		parts = append(parts, t[from:])
		return c.clauses(parts, talk, inCart)
	}

	switch {
	case reHello.MatchString(t):
		return Plan{Kind: Help}
	case reEmpty.MatchString(t):
		return Plan{Kind: Empty}
	case reStatus.MatchString(full):
		return Plan{Kind: Status}
	case reOut.MatchString(t):
		return Plan{Kind: Checkout}
	case reCart.MatchString(t):
		return Plan{Kind: Cart}
	case reHowTo.MatchString(full) || reHowTo.MatchString(t):
		return Plan{Kind: HowTo}
	case reAsk.MatchString(full) && !reHave.MatchString(full) && !strings.HasPrefix(full, "how much") && !reAdd.MatchString(t):
		switch {
		case rePay.MatchString(full):
			return Plan{Kind: Pay}
		case reHours.MatchString(full):
			return Plan{Kind: Hours}
		case reWhere.MatchString(full) && rePlace.MatchString(full):
			return Plan{Kind: Where}
		case rePickup.MatchString(full):
			return Plan{Kind: HowTo}
		}
	case t == "hours":
		return Plan{Kind: Hours}
	case t == "address" || t == "location":
		return Plan{Kind: Where}
	}

	// "Don't add coke", "I'm allergic to nuts", "no onions": never a reason
	// to change the cart or to suggest the thing. "No" may be in a name.
	if reNot.MatchString(full) || reNoWord.MatchString(t) && !c.saysNo(t) {
		return Plan{Kind: Refusal}
	}
	last := 0
	if _, ok := c.Product(talk.Last); ok {
		last = talk.Last
	}
	one := func(v Verb, qty, id int) Plan { return Plan{Kind: Items, Items: []Item{c.settle(v, qty, id)}} }
	bare := strings.Trim(toCart.ReplaceAllString(t, ""), " .,")
	if last != 0 {
		if m := reMake.FindStringSubmatch(bare); m != nil {
			if n, ok := number(m[2]); ok {
				return one(Set, n, last)
			}
		}
		if m := reMore.FindStringSubmatch(bare); m != nil {
			if m[1] != "" {
				return one(Add, 1, last)
			}
			if n, ok := number(m[2]); ok && n > 0 {
				return one(Add, n, last)
			}
		}
		if m := reRemove.FindStringSubmatch(bare); m != nil && pronoun(m[1]) {
			return one(Remove, 0, last)
		}
		if m := reTake.FindStringSubmatch(bare); m != nil && pronoun(m[1]) {
			return one(Remove, 0, last)
		}
		if m := reAdd.FindStringSubmatch(bare); m != nil && pronoun(m[1]) {
			return one(Add, 1, last)
		}
	}
	if m := reSet.FindStringSubmatch(bare); m != nil {
		if n, ok := number(m[2]); ok {
			it := c.item(Set, m[1], inCart)
			it.Quantity = n
			return Plan{Kind: Items, Items: []Item{it}}
		}
	}
	if m := reTake.FindStringSubmatch(bare); m != nil {
		return Plan{Kind: Items, Items: c.list(Remove, m[1], inCart)}
	}
	// "Take the coke out of my cart"; "take 2 cokes" alone could mean either.
	// So could "get the coke out of my cart" with a verb that adds.
	if reFrom.MatchString(t) {
		if rest, ok := strings.CutPrefix(bare, "take "); ok {
			return Plan{Kind: Items, Items: c.list(Remove, rest, inCart)}
		}
		if m := reAdd.FindStringSubmatch(bare); m != nil && reOff.MatchString(t) {
			return Plan{Kind: Items, Items: c.list(Remove, m[1], inCart)}
		}
	}
	if m := reRemove.FindStringSubmatch(bare); m != nil {
		return Plan{Kind: Items, Items: c.list(Remove, m[1], inCart)}
	}
	if m := reFind.FindStringSubmatch(bare); m != nil {
		return Plan{Kind: Items, Items: c.list(Find, findEnd.ReplaceAllString(m[1], ""), inCart)}
	}
	if m := reAdd.FindStringSubmatch(bare); m != nil {
		return Plan{Kind: Items, Items: c.list(Add, m[1], inCart)}
	}
	return Plan{Kind: Items, Items: c.list(Find, findEnd.ReplaceAllString(bare, ""), inCart)}
}

// clauses reads a message of several commands in order: "it" is the product
// of the one before. A part that can't be done along with the others stops
// all of them, so nothing is dropped without a word.
func (c *Catalog) clauses(parts []string, talk Talk, inCart map[int]int) Plan {
	out := Plan{Kind: Items}
	cart := maps.Clone(inCart)
	if cart == nil {
		cart = map[int]int{}
	}
	talk = Talk{Last: talk.Last}
	for _, p := range parts {
		if strings.Trim(p, " .,;\n") == "" {
			continue
		}
		one := Read(p, c, talk, cart)
		switch {
		case out.Checkout:
			return Plan{Kind: OneByOne} // something after "check out"
		case one.Kind == Items:
			out.Items = append(out.Items, one.Items...)
			for _, it := range one.Items {
				talk.Last = it.Product
				if it.Product != 0 && it.Verb == Add {
					cart[it.Product] += it.Quantity
				}
			}
		case one.Kind == Empty && len(out.Items) == 0:
			out.Empty, cart = true, map[int]int{}
		case one.Kind == Checkout:
			out.Checkout = true
		default:
			return Plan{Kind: OneByOne}
		}
	}
	if len(out.Items) == 0 || len(out.Items) > maxItems {
		return Plan{Kind: OneByOne}
	}
	return out
}

func clean(s string) string {
	s = punct.Replace(strings.ToLower(s))
	return strings.Trim(spaces.ReplaceAllString(s, " "), " .,\n")
}

func pronoun(s string) bool {
	switch strings.TrimSpace(s) {
	case "it", "that", "this", "them", "those", "that one", "this one", "the last one", "the last item":
		return true
	}
	return false
}

// keep drops IDs the store doesn't publish, and anything past the most Aum
// ever shows.
func (c *Catalog) keep(ids []int) []int {
	var out []int
	for _, id := range ids {
		if _, ok := c.byID[id]; ok && len(out) < maxShown {
			out = append(out, id)
		}
	}
	return out
}

// settle is an item whose product is known.
func (c *Catalog) settle(v Verb, qty, id int) Item {
	p, _ := c.Product(id)
	it := Item{Verb: v, Asked: p.Name, Quantity: qty, Product: id}
	if v == Add && !p.Ready {
		it.Instead = c.alternatives(nil, id, 3)
	}
	return it
}

// among picks the one product of ids that all the words fit.
func (c *Catalog) among(want []string, ids []int) int {
	if len(want) == 0 {
		return 0
	}
	hit := 0
	for _, id := range ids {
		if m := c.match(want, &c.items[c.byID[id]], nil); m.missing == 0 && m.typos == 0 && (m.full || !hasWord(want)) {
			if hit != 0 {
				// Two fit: the one with nothing left over, if there is one.
				return c.find(want, ids).pick
			}
			hit = id
		}
	}
	return hit
}

// list reads one or more products from the rest of a request.
func (c *Catalog) list(v Verb, rest string, inCart map[int]int) []Item {
	var parts []string
	for _, p := range reParts.Split(rest, 4*maxItems) {
		if len(parts) > maxItems {
			break
		}
		p = strings.Trim(bullet.ReplaceAllString(strings.TrimSpace(p), ""), " .,")
		if p == "" {
			continue
		}
		// "coke, 20oz" is one thing.
		if w, _, _ := quantity(p); len(parts) > 0 && !hasWord(w) {
			parts[len(parts)-1] += " " + p
			continue
		}
		// "coke and chips" is two things, "mac and cheese" one, when the
		// store has a product by that name.
		for i, half := range reAnd.Split(p, 2*maxItems) {
			half = strings.Trim(half, " .,")
			switch {
			case half == "":
			case i > 0 && len(parts) > 0 && c.saysAnd(parts[len(parts)-1], half):
				parts[len(parts)-1] += " and " + half
			default:
				parts = append(parts, half)
			}
		}
	}
	var out []Item
	for _, p := range parts[:min(maxItems, len(parts))] {
		// "2 coke, add a sprite": a verb said again.
		if len(parts) > 1 {
			if m := reAdd.FindStringSubmatch(p); m != nil && v == Add {
				p = m[1]
			}
		}
		out = append(out, c.item(v, p, inCart))
	}
	return out
}

// saysAnd reports whether a product's name joins the end of a to the start
// of b with "and" or "&".
func (c *Catalog) saysAnd(a, b string) bool {
	x, y := words(a), words(b)
	return len(x) > 0 && len(y) > 0 && c.ands[[2]string{x[len(x)-1], y[0]}]
}

// item reads one product and how many of it.
func (c *Catalog) item(v Verb, text string, inCart map[int]int) Item {
	if v == Remove {
		text = reAll.ReplaceAllString(text, "")
	}
	want, qty, said := quantity(text)
	it := Item{Verb: v, Asked: strings.TrimSpace(text), Quantity: max(qty, 1),
		Search: strings.Join(slices.DeleteFunc(slices.Clone(want), isMeasure), " ")}
	it.NoCount = v != Find && (said && qty == 0 || reMinus.MatchString(text))
	if v == Remove {
		it.Quantity = qty // 0: all of it
	}
	var among []int
	if v == Remove || v == Set {
		// What is already in the cart is what is meant, when it fits.
		for id := range inCart {
			if _, ok := c.byID[id]; ok {
				among = append(among, id)
			}
		}
		slices.Sort(among)
		if among == nil {
			among = []int{}
		}
		f := c.find(want, among)
		switch {
		case f.pick != 0:
			it.Product = f.pick
		case len(f.all) == 1:
			it.Product = f.all[0]
		default:
			it.offer(f.all)
		}
		return it
	}
	// "3 Musketeers", "5 hour energy": the number is part of a name.
	if whole := words(text); qty > 0 && c.startsName(whole) {
		if f := c.find(whole, nil); len(f.all) > 0 {
			want, it.Quantity = whole, 1
		}
	}
	f := c.find(want, nil)
	if f.pick != 0 {
		it.Product = f.pick
		p, _ := c.Product(f.pick)
		if v == Find {
			// Show what else fits too.
			it.offer(append([]int{f.pick}, slices.DeleteFunc(slices.Clone(f.all), func(id int) bool { return id == f.pick })...))
		}
		if !p.Ready {
			it.Instead = c.alternatives(want, f.pick, 3)
		}
		return it
	}
	it.offer(f.all)
	if len(f.all) == 0 && hasWord(want) {
		it.Instead = c.alternatives(want, 0, 3)
	}
	return it
}

func (it *Item) offer(ids []int) {
	it.Choices, it.More = ids[:min(maxShown, len(ids))], len(ids) > maxShown
}

// startsName reports whether some product has the first two words together,
// a number and the word after it.
func (c *Catalog) startsName(ws []string) bool {
	return len(ws) > 1 && c.counts[[2]string{ws[0], ws[1]}]
}

// saysNo reports whether the text names a product with "no" in its name.
func (c *Catalog) saysNo(t string) bool {
	if m := reAdd.FindStringSubmatch(t); m != nil {
		t = m[1]
	} else if m := reFind.FindStringSubmatch(t); m != nil {
		t = m[1]
	}
	want, _, _ := quantity(t)
	return len(c.find(want, nil).all) > 0
}

// quantity takes how many are wanted off the words of a product: "2 coke",
// "two cokes", "coke x2". said is whether there was a number. A number with
// a unit is a size: "20oz coke", "12 pack of coke".
func quantity(text string) (want []string, qty int, said bool) {
	text = strings.TrimSpace(text)
	if m := reTimes.FindStringSubmatch(text); m != nil {
		if m[2] != "" {
			qty, _ = digits(m[2])
			return words(m[1]), qty, true
		}
		qty, _ = digits(m[3])
		return words(m[4]), qty, true
	}
	raw := split(text)
	for _, a := range same {
		raw = replace(raw, a.from, a.to)
	}
	for len(raw) > 1 && (raw[0] == "a" || raw[0] == "the") {
		raw = raw[1:]
	}
	if len(raw) > 2 && raw[0] == "half" && raw[1] == "dozen" {
		return tidy(raw[2:]), 6, true
	}
	if n, ok := numbers[first(raw)]; ok {
		raw[0] = strconv.Itoa(n)
	}
	ws := tidy(raw)
	if len(ws) > 1 {
		if n, ok := digits(ws[0]); ok {
			return ws[1:], n, true
		}
	}
	return ws, 0, false
}

func first(ws []string) string {
	if len(ws) == 0 {
		return ""
	}
	return ws[0]
}
