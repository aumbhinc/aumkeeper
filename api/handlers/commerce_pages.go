package handlers

import (
	"embed"
	"fmt"
	"html/template"
)

//go:embed commerce_pages/*.html
var commerceTemplates embed.FS

var commercePages = template.Must(template.New("commerce").Funcs(template.FuncMap{
	"money": func(cents int64) string { return fmt.Sprintf("$%d.%02d", cents/100, cents%100) },
	"price": func(cents int64) string { return fmt.Sprintf("%d.%02d", cents/100, cents%100) },
}).ParseFS(commerceTemplates, "commerce_pages/*.html"))
