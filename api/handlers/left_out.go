package handlers

import (
	"log"
	"net/http"

	"aumkeeper/internal/repository"
)

// leftOutShown is how many left-out products a page names.
const leftOutShown = 10

// leftOutView tells the owner which products a bulk step left out because
// they look like tobacco, vapor or alcohol and have no age limit (#1594).
type leftOutView struct {
	Total    int
	Products []repository.LeftOutProduct
	More     int // left out but not named
}

// leftOutQuery marks a redirect after a bulk step that left n products out.
func leftOutQuery(n int) string {
	if n > 0 {
		return "&left=1"
	}
	return ""
}

// loadLeftOut reads the products still waiting for an age check, or nil
// when there are none. Without the list the page still works.
func loadLeftOut(r *http.Request, db repository.CommerceDB, ws int, quotes bool) *leftOutView {
	total, first, err := repository.LeftOutOfBulk(r.Context(), db, ws, quotes, leftOutShown)
	if err != nil {
		log.Printf("left-out products unavailable workspace=%d: %v", ws, err)
		return nil
	}
	if total == 0 {
		return nil
	}
	return &leftOutView{Total: total, Products: first, More: total - len(first)}
}

// leftOutNotice is shared by the online store pages and the owner's review
// page, which use different template sets.
const leftOutNotice = `{{ define "left_out" }}<div id="left-out" class="commerce-notice" role="status">
<p><strong>{{ if eq .Total 1 }}1 product isn't online yet.{{ else }}{{ .Total }} products aren't online yet.{{ end }}</strong> {{ if eq .Total 1 }}It looks{{ else }}They look{{ end }} like something customers may need to be old enough to buy, so we left {{ if eq .Total 1 }}it{{ else }}them{{ end }} out. Open each one and set its age limit. If anyone can buy it, put it online from its own page.</p>
<ul>{{ range .Products }}<li><a class="commerce-link" href="/products/{{ .ID }}#age">{{ .Name }}</a> (looks like {{ .Look }})</li>{{ end }}</ul>
{{ if .More }}<p>And {{ .More }} more. Each one is marked on your <a class="commerce-link" href="/online-store/products">online products</a> list.</p>{{ end }}</div>{{ end }}`
