package handlers

import (
	"aumkeeper/internal/repository"
	"embed"
	"fmt"
	"html/template"
	"net/http"

	"aumkeeper/internal/currency"
)

//go:embed commerce_pages/*.html
var commerceTemplates embed.FS

var commercePages = template.Must(template.New("commerce").Funcs(template.FuncMap{
	"foodicon": foodIcon,
	"shopicon": shopIcon,
	// kitchencard gives a product card its page: a template takes one value.
	"kitchencard": func(page storefrontView, p repository.PublicProduct) kitchenCard { return kitchenCard{page, p} },
	// money writes an amount in a business's currency: every caller says
	// which.
	"money":  func(code string, cents int64) string { return currency.For(code).Plain(cents) },
	"symbol": func(code string) string { return currency.For(code).Symbol },
	"price":  func(cents int64) string { return fmt.Sprintf("%d.%02d", cents/100, cents%100) },
}).ParseFS(commerceTemplates, "commerce_pages/*.html"))

var _ = template.Must(commercePages.Parse(leftOutNotice))

// renderShopMessage tells a shopper what went wrong and what to do next.
func renderShopMessage(w http.ResponseWriter, status int, title, text, link, action string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = commercePages.ExecuteTemplate(w, "message.html", struct{ Title, Text, Link, Action string }{title, text, link, action})
}
