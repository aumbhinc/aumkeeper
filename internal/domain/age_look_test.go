package domain

import "testing"

func TestLooksAgeRestricted(t *testing.T) {
	type product struct{ name, category, brand string }
	for look, list := range map[AgeLook][]product{
		LooksTobacco: {
			{"Marlboro Gold King", "", ""}, {"MARLBORO RED BX", "", ""}, {"CIG CAMEL BLUE", "", ""}, {"CIGS NEWPORT", "", ""}, {"Ciggs assorted", "", ""},
			{"Camel Blue Box", "", ""}, {"Camel", "", ""}, {"Blue 99s", "", "Camel"}, {"Newport Menthol 100s", "", ""}, {"L&M Red Box", "", ""},
			{"Kool Menthol", "", ""},
			{"Camel Blue", "", ""}, {"Newport Red", "", ""}, {"Winston Red", "", ""}, {"Parliament White", "", ""}, {"L&M Blue", "", ""}, {"Montego Red 100s", "", ""},
			{"Djarum Black", "", ""}, {"RAZ DC25000", "", ""}, {"Air Bar", "", ""}, {"Velo Mint", "", ""}, {"Zig Zag", "", ""}, {"चुरोट", "", ""}, {"Surya 20", "", ""}, {"Khaini", "", ""}, {"Bidi", "", ""}, {"Red 100", "Smokes", ""}, {"Red 100", "Smoke Shop", ""}, {"Pall Mall Orange", "", ""}, {"American Spirit Yellow", "", ""},
			{"E-Cig starter", "", ""}, {"ecigs", "", ""}, {"Vape pen", "", ""}, {"Vapes, 5 pack", "", ""}, {"Elf Bar BC5000", "", ""},
			{"Blue Razz Ice 5000 Puffs", "", ""}, {"Mango 25K puff", "", ""}, {"Disposable pod 650mAh", "", ""}, {"Strawberry Ice", "Disposables", ""},
			{"Cool Mint 6mg", "", "ZYN"}, {"ZYN6MG Citrus", "", ""}, {"Nicotine gum", "", ""}, {"General Snus", "", ""}, {"Skoal Classic", "", ""},
			{"Copenhagen Long Cut", "", ""}, {"Grizzly Wintergreen Pouches", "", ""}, {"Red Man chew", "", ""}, {"Wintergreen dip", "", ""}, {"Straight can", "Chew", ""},
			{"Swisher Sweets 2pk", "", ""}, {"Black & Mild", "", ""}, {"Cigarillos grape", "", ""}, {"Premium Cigars", "", ""}, {"Hookah", "", ""},
			{"Shisha double apple", "", ""}, {"Rolling papers", "", ""}, {"Cigarette lighter", "", ""}, {"Red 100s", "Cigarettes", ""}, {"Mystery item", "Tobacco & Vapor", ""},
		},
		LooksAlcohol: {
			{"Craft beer 6 pack", "", ""},
			{"Budlight", "", ""}, {"WhiteClaw", "", ""}, {"Truly Wild Berry", "", ""}, {"Fireball Mini", "", ""}, {"Patron Silver", "", ""}, {"New Amsterdam 50ml", "", ""}, {"Colt 45", "", ""}, {"Barefoot 750ml", "", ""}, {"रक्सी", "", ""}, {"Mango", "Adult Beverages", ""}, {"Rose\u0301 wine", "", ""}, {"BEERS IMPORT", "", ""}, {"Bud Light 12pk", "", ""}, {"BUD LT 24PK CAN", "", ""}, {"Corona Extra", "", ""}, {"Corona 12 pk", "", ""},
			{"Modelo Especial", "", ""}, {"Hazy IPA", "", ""}, {"Chocolate stout", "", ""}, {"Red wine 750ml", "", ""}, {"Rosé wine", "", ""}, {"Pinot Noir", "", ""},
			{"Vodka", "", ""}, {"Birthday cake vodka", "", ""}, {"Whiskeys", "", ""}, {"Irish Whisky", "", ""}, {"Fine whiskies", "", ""}, {"Tequila blanco", "", ""},
			{"Jack Daniel’s Old No. 7", "", ""}, {"Tito's Handmade", "", ""}, {"White Claw Mango", "", ""}, {"Hard seltzer", "", ""}, {"Seltzer hard variety", "", ""},
			{"Hard iced tea", "", ""}, {"Hard root beer", "", ""}, {"Malt liquor 40oz", "", ""}, {"Spiked lemonade", "", ""}, {"Four Loko", "", ""},
			{"Heineken 0.0", "", ""}, {"Black Cherry 12oz", "Beer & Wine", ""}, {"House red", "Spirits", ""}, {"Original 24oz", "", "Heineken"}, {"Beer glass bottle 12 oz", "", ""},
		},
		LooksAdultsOnly: {{"Kratom capsules", "", ""}, {"Kava shot", "", ""}, {"7-OH tablets", "", ""}, {"D8 Gummies", "", ""}, {"Lottery ticket", "", ""}, {"Delta8 gummies", "", ""}, {"CBD oil", "", ""}, {"Glass pipe", "", ""}, {"Bongs", "", ""}},
		"": {
			{"Root beer", "Soda", "A&W"}, {"Ginger beer", "", ""}, {"Ginger Ale 2L", "Soda", ""}, {"Red wine vinegar", "", ""}, {"Beer nuts", "Snacks", ""},
			{"Beer cheese dip", "", ""}, {"Beer battered fish", "", ""}, {"Wine glasses, set of 4", "", ""}, {"Cooking spray", "", ""}, {"Rum raisin ice cream", "", ""},
			{"Vanilla extract", "", ""}, {"Bourbon vanilla beans", "", ""}, {"Vodka sauce", "", ""}, {"Whiskey BBQ sauce", "", ""},
			{"Non-alcoholic beer", "", ""}, {"Heineken Non-Alcoholic", "Beer", "Heineken"}, {"Alcohol-free wine", "", ""}, {"Sparkling juice", "Non-Alcoholic Drinks", ""},
			{"Rubbing alcohol", "First aid", ""}, {"Alcohol wipes", "", ""}, {"Lighter", "", "Bic"}, {"Highlighters", "", ""}, {"Candy cigarettes", "Candy", ""},
			{"Bubble gum cigars", "", ""}, {"French onion dip", "", ""}, {"Dip sauce", "", ""}, {"Dog chews", "Pets", ""}, {"Chewing gum", "Gum", ""}, {"Vitamin C chews", "", ""},
			{"Camel blue scarf", "", ""}, {"Newport red chair", "", ""}, {"Winston action figure", "", ""}, {"Barefoot sandals", "", ""}, {"Colt pony toy", "", ""}, {"Zig zag scissors", "", ""},
			{"Beer cups", "", ""}, {"Wine bag", "", ""}, {"Stout boots", "", ""}, {"Gin Gins", "", ""}, {"Cooking wine", "", ""}, {"Smoke detector", "Hardware", ""}, {"चिया", "", ""}, {"Surya namaskar mat", "", ""},
			{"Camel wool coat", "Clothing", ""}, {"Camel scarf 100% wool", "", ""}, {"Marlboro County map", "", ""}, {"Newport Beach postcard", "", ""},
			{"Kool-Aid Cherry Box", "", ""}, {"Cocoa Puffs", "", ""}, {"Cheese puffs 200 g", "", ""}, {"Puffs tissues 180 ct", "", ""}, {"Disposable gloves", "", ""},
			{"Paper plates", "Disposables", ""}, {"Disposable camera", "", ""}, {"Vicks VapoRub", "", ""}, {"Vapor rub", "", ""}, {"Butterscotch", "", ""}, {"Scotch tape", "", "Scotch"},
			{"Lemonade hard candy", "", ""}, {"Hard boiled eggs", "", ""}, {"Cold brew coffee", "", ""}, {"Ginger root", "", ""}, {"Aleppo pepper", "", ""}, {"Seltzer water lime", "", ""},
			{"Cocktail sauce", "", ""}, {"Smoked turkey", "Deli", ""}, {"Smoke detector", "", ""}, {"Grizzly bear plush", "", ""}, {"Corona typewriter ribbon", "", ""},
			{"Blunt tip scissors", "", ""}, {"Pipe wrench", "", ""}, {"Beer bottle opener", "", ""}, {"Capri Sun box", "", ""}, {"Delta 8 in. faucet", "", ""}, {"Gloves L/M box", "", ""}, {"Gum", "Candy", ""}, {"", "", ""},
		},
	} {
		for _, p := range list {
			if got := LooksAgeRestricted(p.name, p.category, p.brand); got != look {
				t.Errorf("LooksAgeRestricted(%q, %q, %q) = %q, want %q", p.name, p.category, p.brand, got, look)
			}
		}
	}
}

func BenchmarkLooksAgeRestricted(b *testing.B) {
	for i := 0; i < b.N; i++ {
		LooksAgeRestricted("Organic Peanut Butter Crunchy 16 oz jar", "Grocery", "Farm Table")
	}
}
