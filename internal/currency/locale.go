package currency

// Locale is what a document or export needs to know about a business: its
// country (paper size) and the currency of its amounts. Both are
// workspaces columns; empty means the default.
type Locale struct{ Country, Currency string }
