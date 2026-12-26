package domain

import (
	"strconv"
	"strings"
	"unicode"
)

// AgeLook says what kind of age-limited product something looks like, in
// words that follow "This looks like" (#1594). "" means it doesn't.
type AgeLook string

const (
	LooksTobacco    AgeLook = "tobacco or vapor"
	LooksAlcohol    AgeLook = "alcohol"
	LooksAdultsOnly AgeLook = "an adults-only item"
)

// LooksAgeRestricted guesses from a product's name, category and brand
// whether it is tobacco, vapor, alcohol or another item stores often keep
// for adults. It is only a reason to ask the owner: it says nothing about
// the law, and an unusual name can still be missed. The owner's answer is
// the age limit on the product page (products.min_age).
//
// It compares whole words, so "ginger" is not gin and "aleppo" is not ale.
// When a word is usually, but not always, such a product it asks. Choices
// worth knowing:
//   - Kratom, CBD, THC, pipes and rolling papers ask: rules differ by
//     place, and the owner knows theirs.
//   - "Cigarette lighter" asks; a plain "lighter" doesn't.
//   - A name that says non-alcoholic doesn't ask about alcohol, even with a
//     beer brand or in a beer category: the name answers the question.
//     "Zero" or "0.0" alone still asks.
//   - Brands that are also everyday words (Camel, Newport, Corona) ask only
//     in the brand field, alone, or beside a word such as "box" or "menthol".
func LooksAgeRestricted(name, category, brand string) AgeLook {
	n, c, b := ageWords(name), ageWords(category), ageWords(brand)
	noAlcohol := hasPhrase(n, noAlcoholPhrases)
	found := func(looks ...AgeLook) AgeLook {
		for _, l := range looks {
			if l != "" && !(l == LooksAlcohol && noAlcohol) {
				return l
			}
		}
		return ""
	}
	return found(
		ageLookIn(n, agePhrases), ageLookPuffs(n), ageLookHard(n), ageLookEverydayBrand(n),
		ageLookIn(c, ageCategoryPhrases), ageLookIn(c, agePhrases), ageLookDisposables(c, n),
		ageLookIn(b, agePhrases), everydayBrandNames[strings.Join(b, " ")].look,
	)
}

// ageWords splits text into lowercase words. Apostrophes are dropped
// ("Jack Daniel's" is jack daniels), letters and digits are split apart
// ("5000puffs", "Delta8"), and common accents are removed.
func ageWords(s string) []string {
	var words []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			words = append(words, string(cur))
			cur = cur[:0]
		}
	}
	for _, r := range strings.ToLower(s) {
		if plain, ok := plainLetters[r]; ok {
			r = plain
		}
		switch {
		case r == '\'' || r == '’' || (r >= 0x300 && r <= 0x36f): // apostrophes and loose accents
		case unicode.IsMark(r) && len(cur) > 0: // vowel signs, as in Nepali
			cur = append(cur, r)
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			if len(cur) > 0 && unicode.IsDigit(r) != unicode.IsDigit(cur[len(cur)-1]) {
				flush()
			}
			cur = append(cur, r)
		default:
			flush()
		}
	}
	flush()
	return words
}

var plainLetters = map[rune]rune{'á': 'a', 'à': 'a', 'ä': 'a', 'â': 'a', 'é': 'e', 'è': 'e', 'ê': 'e', 'í': 'i', 'ó': 'o', 'ö': 'o', 'ô': 'o', 'ú': 'u', 'ü': 'u', 'ñ': 'n'}

// singular undoes a regular English plural.
func singular(w string) string {
	switch {
	case len(w) > 4 && strings.HasSuffix(w, "ies"):
		return w[:len(w)-3] + "y"
	case len(w) > 4 && (strings.HasSuffix(w, "ches") || strings.HasSuffix(w, "xes") || strings.HasSuffix(w, "sses")):
		return w[:len(w)-2]
	case len(w) > 2 && strings.HasSuffix(w, "s") && !strings.HasSuffix(w, "ss"):
		return w[:len(w)-1]
	}
	return w
}

// phraseSet indexes phrases by their first word.
type phraseSet map[string][]agePhrase

type agePhrase struct {
	rest []string
	look AgeLook
}

// add puts comma-separated phrases in the set, written in the singular.
func (s phraseSet) add(look AgeLook, list string) phraseSet {
	for _, p := range strings.Split(list, ",") {
		if w := strings.Fields(p); len(w) > 0 {
			s[w[0]] = append(s[w[0]], agePhrase{w[1:], look})
		}
	}
	return s
}

// at returns the longest phrase that starts at words[i] and its length in
// words, 0 when there is none.
func (s phraseSet) at(words []string, i int) (AgeLook, int) {
	var look AgeLook
	n := 0
	try := func(first string) {
		for _, p := range s[first] {
			if len(p.rest)+1 <= n || i+len(p.rest) >= len(words) {
				continue
			}
			ok := true
			for j, w := range p.rest {
				if got := words[i+1+j]; got != w && singular(got) != w {
					ok = false
					break
				}
			}
			if ok {
				look, n = p.look, len(p.rest)+1
			}
		}
	}
	try(words[i])
	if one := singular(words[i]); one != words[i] {
		try(one)
	}
	return look, n
}

func hasPhrase(words []string, s phraseSet) bool {
	for i := range words {
		if _, n := s.at(words, i); n > 0 {
			return true
		}
	}
	return false
}

// ageLookIn finds a phrase of the set, stepping over harmless ones ("root
// beer") and over alcohol words that only describe the thing named right
// after them ("wine vinegar", "beer mug").
func ageLookIn(words []string, s phraseSet) AgeLook {
	for i := 0; i < len(words); {
		_, skip := harmlessPhrases.at(words, i)
		look, n := s.at(words, i)
		if skip > 0 && skip >= n {
			i += skip
			continue
		}
		if n > 0 {
			next := i + n
			if look != LooksAlcohol || next >= len(words) || !madeWith[singular(words[next])] || hasWord(words[next:], "bottle") {
				return look
			}
			i = next
			continue
		}
		i++
	}
	return ""
}

func hasWord(words []string, list ...string) bool {
	for _, w := range words {
		for _, x := range list {
			if w == x || singular(w) == x {
				return true
			}
		}
	}
	return false
}

// ageLookPuffs is a vape sold by its puff count ("Blue Razz 5000 puffs",
// "15K puff"), or a disposable with a battery, pod or nicotine strength.
func ageLookPuffs(words []string) AgeLook {
	for i := 1; i < len(words); i++ {
		if singular(words[i]) != "puff" {
			continue
		}
		if n, err := strconv.Atoi(words[i-1]); words[i-1] == "k" || (err == nil && n >= 200) {
			return LooksTobacco
		}
	}
	if hasWord(words, "disposable") && hasWord(words, "puff", "mah", "nic", "pod") {
		return LooksTobacco
	}
	return ""
}

// ageLookHard is "hard lemonade", "hard iced tea" or "seltzer, hard", but
// not "lemonade hard candy".
func ageLookHard(words []string) AgeLook {
	drink := func(i int) bool {
		return i >= 0 && i < len(words) && hasWord(words[i:i+1], "seltzer", "cider", "lemonade", "tea", "soda", "kombucha", "beer", "punch", "coffee")
	}
	for i, w := range words {
		if w != "hard" || (i+1 < len(words) && hasWord(words[i+1:i+2], "candy", "boiled", "shell", "cheese")) {
			continue
		}
		if drink(i-1) || drink(i+1) || drink(i+2) {
			return LooksAlcohol
		}
	}
	return ""
}

// ageLookDisposables is the category "Disposables": vapes in a smoke shop,
// but cups and gloves in a grocery.
func ageLookDisposables(category, name []string) AgeLook {
	if len(category) == 1 && singular(category[0]) == "disposable" &&
		!hasWord(name, "cup", "plate", "bowl", "lid", "fork", "spoon", "knife", "knives", "cutlery", "napkin", "straw", "tray",
			"container", "bag", "glove", "mask", "apron", "towel", "razor", "diaper", "camera", "foil", "wrap", "lighter") {
		return LooksTobacco
	}
	return ""
}

// ageLookEverydayBrand is a brand that is also an everyday word: it counts
// when it is the whole name, or starts the name beside one of its words.
func ageLookEverydayBrand(words []string) AgeLook {
	if e := everydayBrandNames[strings.Join(words, " ")]; e.look != "" {
		return e.look
	}
	for size := 1; size <= 2 && size < len(words); size++ {
		e := everydayBrandNames[strings.Join(words[:size], " ")]
		if e.look != "" && !hasPhrase(words, harmlessPhrases) && (hasPhrase(words[size:], e.beside) || onlyVariants(words[size:])) {
			return e.look
		}
	}
	return ""
}

// onlyVariants says whether every word is a color, a strength or a number,
// as on a distributor's price list: "Camel Blue", "Winston Red 100". One
// other word ("Camel blue scarf") makes it something else.
func onlyVariants(words []string) bool {
	for _, w := range words {
		if _, err := strconv.Atoi(w); err != nil && !variantWords[w] {
			return false
		}
	}
	return len(words) > 0
}

var variantWords = func() map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields("red blue gold silver white black green orange yellow purple platinum smooth classic original select mellow full light lights s ks mini blanco reposado anejo") {
		out[w] = true
	}
	return out
}()

type everydayBrand struct {
	look   AgeLook
	beside phraseSet
}

var everydayBrandNames = func() map[string]everydayBrand {
	out := map[string]everydayBrand{}
	add := func(look AgeLook, beside, names string) {
		set := phraseSet{}.add(look, beside)
		for _, n := range strings.Split(names, ",") {
			out[strings.TrimSpace(n)] = everydayBrand{look, set}
		}
	}
	add(LooksTobacco, "box, bx, king, ks, 100 s, 72 s, carton, ctn, menthol, crush, filter, lights, turkish, soft pack, full flavor",
		"camel, newport, winston, salem, kool, parliament, maverick, chesterfield, seneca, l m, montego, zig zag, surya, shikhar")
	add(LooksTobacco, "wintergreen, long cut, fine cut, pouch, straight, snuff, mg, dip, chew, mint, citrus, spearmint, peppermint",
		"copenhagen, grizzly, kodiak, longhorn, stokers, red man, red seal, velo, rogue")
	add(LooksTobacco, "honey, russian cream, sweet aromatic, wild, 5 pk, 8 pk",
		"backwoods, white owl")
	add(LooksAlcohol, "extra, light, lt, lite, premier, familiar, pk, pack, can, bottle, btl, oz, ml, keg, ale, wild berry",
		"corona, busch, blue moon, high noon, truly, fireball, keystone, tecate, patron, malibu, new amsterdam, barefoot, colt")
	return out
}()

// Phrases are written in the singular; plurals match too.
var agePhrases = phraseSet{}.
	add(LooksTobacco, `tobacco, cigarette, cigaret, cig, cigg, ciggy, cigt, cigar, cigarillo, cgr, cigarro, ecig, ecigarette, nicotine, nic,
		vape, vaping, vaporizer, vapor pen, vapor kit, vapor pod, vapor juice, vapor liquid, vapor device, e juice, ejuice, e liquid, eliquid,
		hookah, shisha, sheesha, snus, snuff, chewing tobacco, loose leaf chew, long cut chew, wintergreen chew, wintergreen dip, long cut dip,
		wintergreen long cut, wintergreen pouch, blunts, blunt wrap, rolling paper, pre rolled cone, raw cone, zig zag paper, zig zag wrap, zig zag cone`).
	add(LooksTobacco, `marlboro, pall mall, virginia slim, american spirit, lucky strike, benson hedges, usa gold, eagle 20 s,
		skoal, zyn, levi garrett, swisher, black mild, dutch master, phillies, juul, vuse, njoy, puff bar, elf bar, elfbar, geek bar, geekbar,
		geekvape, lost mary, breeze smoke, esco bar, flum, mr fog, raz tn, raz dc, air bar, djarum, bidi, beedi, khaini, चुरोट, सुर्ती, खैनी, smok, vaporesso, voopoo, suorin, iqos`).
	add(LooksAdultsOnly, `kratom, cbd, thc, thca, hhc, delta 8, delta 9, delta 10, cannabis, marijuana, hemp flower, pre roll, preroll,
		kava, 7 oh, 7 hydroxy, d 8 gummy, d 9 gummy, d 8 vape, d 9 vape, lottery ticket, lotto ticket, scratch off ticket, scratcher,
		bong, glass pipe, hand pipe, smoking pipe`).
	add(LooksAlcohol, `beer, ale, lager, stout, pilsner, pilsener, ipa, hefeweizen, malt liquor, malt beverage, cerveza, wine, vino, champagne, prosecco,
		sangria, chardonnay, cabernet, merlot, pinot, sauvignon, riesling, moscato, malbec, zinfandel, sake, soju, vodka, whiskey, whisky, bourbon,
		single malt, malt scotch, blended scotch, tequila, mezcal, rum, gin, brandy, cognac, vermouth, liqueur, liquor, licor, schnapps, absinthe,
		moonshine, spiked, alcoholic, canned cocktail`).
	add(LooksAlcohol, `budweiser, bud light, bud lt, bud lite, coors, corona extra, modelo, heineken, michelob, busch light, busch lt, miller lite, miller lt,
		miller high life, pabst, stella artois, dos equis, guinness, sam adams, samuel adams, natural light, natty light, yuengling, four loko, 4 loko,
		steel reserve, white claw, twisted tea, mikes hard, smirnoff, budlight, whiteclaw, रक्सी, बियर, jack daniel, jim beam, jameson, crown royal, hennessy, bacardi, captain morgan,
		jose cuervo, don julio, titos, absolut, grey goose, ketel one, svedka, jagermeister, johnnie walker, makers mark, tanqueray, bombay sapphire,
		everclear, josh cellar, sutter home, yellow tail, franzia`)

// ageCategoryPhrases mean this only as a category.
var ageCategoryPhrases = phraseSet{}.
	add(LooksTobacco, "vapor, smoking, smoke, smoke shop, smokeless, otp, chew, dip chew").
	add(LooksAdultsOnly, "lottery").
	add(LooksAlcohol, "alcohol, spirits, scotch, seltzer hard, adult beverage")

// noAlcoholPhrases in a name answer the question about alcohol.
var noAlcoholPhrases = phraseSet{}.add("", `non alcoholic, nonalcoholic, non alcohol, non alc, alcohol free, zero alcohol, no alcohol, 0 alcohol`)

// harmlessPhrases hold a listed word but are something else.
var harmlessPhrases = phraseSet{}.add("", `root beer, ginger beer, birch beer, butter beer, ginger ale, beer can chicken, beer bottle opener, wine bottle opener,
	non alcoholic, nonalcoholic, non alcohol, alcohol free, rubbing alcohol, isopropyl alcohol, alcohol wipe, alcohol pad, alcohol swab, alcohol prep,
	rum cake, rum raisin, cooking wine, gin gin, smoke detector, smoke alarm, kava bowl, vodka cream sauce, gin rummy, bourbon vanilla, sake roll, sake nigiri, sake sashimi,
	candy cigarette, gum cigarette, chocolate cigarette, gum cigar, chocolate cigar, cigarette pant, cigarette jean, cigarette trouser,
	vapor rub, vapor barrier, vapor steam, steam vaporizer, vicks vaporizer, kool aid, smoking gun, dog chew, pet chew,
	marlboro county, marlboro township, marlboro nj, marlboro college, new marlboro, delta 8 in, delta 9 in, delta 10 in, delta 8 inch, delta 9 inch, delta 10 inch`)

// madeWith are things that, right after an alcohol word, are what the
// product really is: beer cheese, wine glasses, bourbon barbecue sauce.
var madeWith = func() map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields(`vinegar glass mug stein tumbler goblet flute decanter opener corkscrew cork stopper aerator rack chiller fridge stone koozie coozie cup bag boot
		nut cheese batter battered bread brat bratwurst sausage salami chicken sauce marinade mustard glaze bbq barbecue jelly jam gum candy extract flavoring
		seasoning yeast candle soap shampoo shirt tshirt sign pong lipstick`) {
		out[w] = true
	}
	return out
}()
