package services

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"aumkeeper/internal/sheetimport"
)

// Lists laid out as registers, suppliers and restaurants publish them, with
// made-up products (#1395). Each product is "name|variant|sku|barcode|price|
// cost|stock|category", or the start of why it isn't added.
func TestImportVendorLayouts(t *testing.T) {
	for name, c := range map[string]struct {
		src  string
		want []string
		note string
	}{
		"Clover's product code is the UPC": {
			"Name,Price,Cost,Product Code,SKU,Quantity\nWater,1.99,0.60,041259001912,BW-1,48\n",
			[]string{"Water||BW-1|041259001912|1.99|0.6|48|"}, ""},
		"Lightspeed X: options and one outlet's stock": {
			"handle,sku,name,product_category,variant_option_one_name,variant_option_one_value,variant_option_two_name,variant_option_two_value,supply_price,retail_price,inventory_Main\n" +
				"sock,1,Sock,Socks,Size,S,Color,Grey,4,11,6\nsock,2,Sock,Socks,Size,M,Color,Grey,4,11,9\nwater,3,Water,Drinks,,,,,1,2,48\n",
			[]string{"Sock|S / Grey|1||11|4|6|Socks", "Sock|M / Grey|2||11|4|9|Socks", "Water||3||2|1|48|Drinks"}, ""},
		"stock of several outlets is not guessed": {
			"sku,name,supply_price,retail_price,inventory_Main,inventory_Airport\n1,Sock,4,11,6,2\n",
			[]string{"Sock||1||11|4|0|"}, "stock for several locations (inventory_Main, inventory_Airport)"},
		"Lightspeed R": {
			"Description,UPC,Custom SKU,Default Cost,Default - Price,MSRP - Price,Shop Quantity on Hand\nPump,041111001395,BK-1,20,45,49,3\n",
			[]string{"Pump||BK-1|041111001395|45|20|3|"}, "name is read from Description"},
		"Toast's modifiers are not products": {
			"Entity type,Name,PLU,Price,Menu group(s)\nMENU_ITEM,Burger,101,12.50,Mains\nMODIFIER,Extra Cheese,,1.50,\n",
			[]string{"Burger||101||12.5|0|0|Mains", "This is a modifier"}, ""},
		"GTIN-14 codes scan as printed": {
			"Name,UPC/PLU,Department,Retail Price\nOil,00041259001912,Food,1.99\n",
			[]string{"Oil|||041259001912|1.99|0|0|Food"}, "extra zeros in front"},
		"sizes in their own column": {
			"Dept,UPC,Description,Size,Case Pack,Case Cost,Unit Cost,Retail\nSODA,041259001912,Cola,20 oz,24,26.4,1.10,2.29\nSODA,041111001395,Cola,2 L,8,16,2,3.29\n",
			[]string{"Cola|20 oz||041259001912|2.29|1.1|0|SODA", "Cola|2 L||041111001395|3.29|2|0|SODA"}, ""},
		"a supplier's unit price may be the cost": {
			"Item #,Description,Units/Case,Case Price,Unit Price,SRP\nR1,Sauce,12,30,2.50,4.99\n",
			[]string{"Your list has both Unit Price and SRP"}, "choose the one your customers pay"},
		"a supplier's price may be for a case": {
			"Item #,Description,Pack Size,Price,Suggested Retail\nR1,Sauce,12/16 oz,30,4.99\n",
			[]string{"Your list has both Price and Suggested Retail"}, "choose the one your customers pay"},
		"a price beside a suggested one": {
			"Name,Price,MSRP\nSauce,3,4.99\n", []string{"Sauce||||3|0|0|"}, "both Price and MSRP"},
		"a case's cost": {
			"Description,Pack,Cost,Retail\nCandy bar,24,19.20,1.79\n",
			[]string{"Candy bar||||1.79|19.2|0|"}, "costs more than it sells for, such as Candy bar (row 2)"},
		"a menu with a row for each size": {
			"Dish,Size,Price,Section,Description\nPizza,Small,11,Mains,\"Tomato, basil\"\nPizza,Large,16,Mains,\"Tomato, basil\"\nBread,,5,Sides,\n",
			[]string{"Pizza|Small|||11|0|0|Mains", "Pizza|Large|||16|0|0|Mains", "Bread||||5|0|0|Sides"}, ""},
		"a menu with a column for each size": {
			"Menu Item,Small,Large\nPizza,11,16\n", []string{"Your list has a column for each size (Small, Large)"}, ""},
		"variants without a family": {
			"Product,Variant,SKU,Price\nCandle,Rose,C1,12\nMatches,,M,2\n",
			[]string{"Candle|Rose|C1||12|0|0|", "Matches||M||2|0|0|"}, ""},
		"accounting format's zero and a code made a date": {
			"Name,SKU,Price,Cost\nTea,T1, $ 2.50 , $ -   \nBolt,4-Mar,1,1\n",
			[]string{"Tea||T1||2.5|0|0|", "The spreadsheet turned"}, ""},
		"Shopify's apostrophes, and no stock": {
			"Handle,Title,Variant SKU,Variant Barcode,Variant Price\nmug,Mug,'00451,'041111001395,9\n",
			[]string{"Mug||00451|041111001395|9|0|0|"}, "no stock figures"},
		"Shopify, saved again by Excel": {
			"Handle,Title,Variant SKU,Variant Barcode,Variant Price\na,A,1,41000001000,9\nb,B,2,41037001134,9\nc,C,3,41074001265,9\n",
			[]string{"A||1|041000001000|9|0|0|", "B||2|041037001134|9|0|0|", "C||3|041074001265|9|0|0|"}, "put back"},
		"Square's price per location": {
			"Token,Item Name,Variation Name,SKU,Price,Price Main,Price Airport\n1,Tote,Regular,T,,15.00,15.00\n2,Mug,Regular,M,9.00,,10.00\n",
			[]string{"Tote||T||15|0|0|", "Mug||M||9|0|0|"}, "1 item has a different price at one of your locations"},
		"Clover's hidden items": {
			"Name,Price,Price Type,Hidden\nTea,2,Fixed,No\nOld tea,1,Fixed,Yes\n",
			[]string{"Tea||||2|0|0|", "Your file marks this as not for sale (Hidden: Yes)"}, "1 row is marked as not for sale"},
		"Lightspeed's inactive items, and a blank": {
			"name,supply_price,retail_price,active\nTea,1,2,1\nMug,1,3,0\nPan,1,4,\n",
			[]string{"Tea||||2|1|0|", "Your file marks this as not for sale (active: 0)", "Pan||||4|1|0|"}, "We can't tell whether you still sell 1 product: active says empty"},
		"Petrosoft's inactive items": {
			"Name,Current Retail,Inactive,Is Not For Sale\nTea,2,0,0\nMug,3,1,0\nIce,3,0,1\n",
			[]string{"Tea||||2|0|0|", "Your file marks this as not for sale (Inactive: 1)", "Your file marks this as not for sale (Is Not For Sale: 1)"}, "2 rows are marked"},
		"Shopify's status is its first row's": {
			"Handle,Title,Option1 Name,Option1 Value,Variant SKU,Variant Price,Status,Hidden (product.metafields.custom.hidden)\n" +
				"tee,Tee,Size,S,1,9,draft,\ntee,,,M,2,9,,\nmug,Mug,,,3,5,active,true\ncup,Cup,,,4,5,unlisted,\nold,Old,,,5,5,archived,\n",
			[]string{"Tee|S|1||9|0|0|", "Tee|M|2||9|0|0|", "Mug||3||5|0|0|", "Cup||4||5|0|0|", "Old||5||5|0|0|"},
			"2 products come in as a draft, as your file says, so they are not for sale yet.|1 product comes in as archived"},
		"Square's archived and unsellable items": {
			"Token,Item Name,Variation Name,SKU,Price,Archived,Sellable\n1,Tea,Regular,T,2,N,Y\n2,Mug,Regular,M,3,Y,Y\n3,Flour,Regular,F,1,N,N\n",
			[]string{"Tea||T||2|0|0|", "Mug||M||3|0|0|", "Your file marks this as not for sale (Sellable: N)"}, "1 product comes in as archived"},
		"marks that aren't clear are said": {
			"Name,Price,Active,Status\nTea,2,x,In stock\nMug,3,,Seasonal\n",
			[]string{"Tea||||2|0|0|", "Mug||||3|0|0|"}, "Active says empty. It is read like the others. Delete it from the file if you don't sell it.|We can't tell whether you still sell 1 product: Status says Seasonal"},
		"a supplier's count is not stock": {
			"Item #,Description,Count,Cost,SRP\nC1,Belts,24,0.80,1.79\n",
			[]string{"Belts||C1||1.79|0.8|0|"}, "Count is not used"},
		"a count without a supplier's columns is stock": {
			"Name,Case Pack,Count,Retail\nBelts,24,24,2\nMints,12,12,1\n", []string{"Belts||||2|0|24|", "Mints||||1|0|12|"}, ""},
		"a count no pack has is stock": {
			"Name,Count,Cost,MSRP\nBelts,24,1,2\nMints,7,1,2\nGum,12,1,2\n", []string{"Belts||||2|1|24|", "Mints||||2|1|7|", "Gum||||2|1|12|"}, "read from MSRP"},
		"a count of what is there": {
			"Name,Count,Price\nBelts,24,2\nMints,17,1\n", []string{"Belts||||2|0|24|", "Mints||||1|0|17|"}, ""},
		"no pack holds nothing": {
			"Name,Case Pack,Count,Retail\nBelts,24,12,2\nMints,12,0,1\n", []string{"Belts||||2|0|12|", "Mints||||1|0|0|"}, ""},
		"Toast's row without a price before the one with it": {
			"Entity type,Name,PLU,Price\nMENU_ITEM,Burger,101,\nMENU_ITEM,Burger,101,12.50\nMENU_ITEM,Soup,,\nMODIFIER,Soup,,1\nMENU_ITEM,Soup,,5\nMENU_ITEM,Fish,103,\nMENU_ITEM,Fish,104,9\n",
			[]string{"This row has no price. Row 3 is the same item", "Burger||101||12.5|0|0|", "This row has no price. Row 6 is", "This is a modifier", "Soup||||5|0|0|", "Fish||103||0|0|0|", "Fish||104||9|0|0|"}, "1 product has no price"},
		"a weight in stock": {
			"Name,Price,Stock\nTurkey,12,4.25\nHam,9,3 lb\nCola,2,12 ea\n",
			[]string{"Opening stock must be a whole number, zero or more. This row says 4.25. Parts of a unit, such as weights, can't be kept yet: round it", "Opening stock must be a whole number, zero or more. This row says 3 lb. Parts", "Opening stock must be a whole number, zero or more. This row says 12 ea. Write only a whole number"}, ""},
		"inactive rows still show how the file writes barcodes": {
			"Name,UPC,Price,Inactive\nA,41000001000,9,no\nB,41037001134,9,yes\nC,41074001265,9,yes\n",
			[]string{"A|||041000001000|9|0|0|", "Your file marks", "Your file marks"}, "1 barcode had lost"},
	} {
		r, ok := reading(t, c.src, ImportMapping{})
		if !ok {
			t.Errorf("%s: no name %s", name, r.broken)
			continue
		}
		plan, err := NewProductService(&fakeProductRepo{}).planTable(context.Background(), 1, r.table)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for n, row := range plan.Rows {
			p := row.product
			s := fmt.Sprintf("%s|%s|%s|%s|%v|%v|%d|%s", p.Name, p.Variant, p.SKU, strings.Join(p.Barcodes, " "), p.Price, p.Cost, p.StockQuantity, p.Category)
			if row.Outcome != ImportCreate {
				s = row.Reason
				if n < len(c.want) && strings.HasPrefix(s, c.want[n]) {
					s = c.want[n]
				}
			}
			got = append(got, s)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s:\ngot  %q\nwant %q", name, got, c.want)
		}
		if notes := strings.Join(plan.Notes, "|"); !strings.Contains(notes, c.note) {
			t.Errorf("%s: notes %q don't say %q", name, notes, c.note)
		}
	}
}

// Remarks that only some products have are not the products' names.
func TestImportDoesNotTakeRemarksForNames(t *testing.T) {
	if r, ok := reading(t, "Artikel,Description,Price\nTee,,2\nTasse,blue,3\nTopf,,4\n", ImportMapping{}); ok {
		t.Errorf("the name is read from column %d", r.mapping.Columns["name"])
	}
}

func TestImportSaysHiddenRowsAreRead(t *testing.T) {
	r, _ := readImport([]sheetimport.Row{
		{Line: 1, Cells: []string{"Name", "Price"}}, {Line: 2, Cells: []string{"Tea", "2"}}, {Line: 3, Cells: []string{"Old tea", "1"}, Hidden: true},
	}, ImportMapping{})
	if notes := strings.Join(r.table.notes, "|"); len(r.table.body) != 2 || !strings.Contains(notes, "1 row is hidden") || !strings.Contains(notes, "line 3") {
		t.Errorf("%d rows, %q", len(r.table.body), notes)
	}
}
