package services

// skuLetters leaves out characters that are easily mixed up when read out
// or typed (0 and O, 1, I and L) and the other vowels, so that a code never
// spells a word.
const skuLetters = "23456789BCDFGHJKMNPQRSTVWXYZ"

// shortSKU is the code of a product whose owner typed none (#1452), such as
// SKU-7K3M9QXD: short enough to read out, to type at the register and to
// print whole on an invoice. There are 28^8 of them, about 378 billion, and
// the database keeps each code unique in its business.
func shortSKU(n uint64) string {
	code := []byte("SKU-........")
	for i := len(code) - 1; i >= len("SKU-"); i-- {
		code[i] = skuLetters[n%uint64(len(skuLetters))]
		n /= uint64(len(skuLetters))
	}
	return string(code)
}
