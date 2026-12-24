package domain

// Ways to pay outside the United States. They reuse the stored keys, so the
// books, the cash drawer and exports treat them like any other payment, and
// each is recorded by hand once the owner has the money.
var localPaymentMethods = map[string][]PaymentMethod{
	"NP": {
		{PayCash, "Cash", ""},
		{PayBankTransfer, "Bank transfer or QR", "Transfer reference"},
		{PayOther, "eSewa, Khalti or other", "Which one, and its transaction ID"},
		{PayCard, "Card", "Last 4 digits or receipt number"},
		{PayCheck, "Cheque", "Cheque number"},
	},
}

// PaymentMethodsIn lists the ways to pay offered to a business in a country
// (an ISO code), most common first.
func PaymentMethodsIn(country string) []PaymentMethod {
	if m, ok := localPaymentMethods[country]; ok {
		return m
	}
	return PaymentMethods
}

// PaymentMethodLabelIn names a payment as that business sees it. A payment
// recorded by a method no longer offered there keeps its own name.
func PaymentMethodLabelIn(country, key string) string {
	for _, m := range localPaymentMethods[country] {
		if m.Key == key {
			return m.Label
		}
	}
	return PaymentMethodLabel(key)
}

// ValidPaymentMethod reports whether key can be recorded.
func ValidPaymentMethod(key string) bool {
	for _, m := range PaymentMethods {
		if m.Key == key {
			return true
		}
	}
	return false
}
