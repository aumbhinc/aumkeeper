package handlers

import (
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
)

// users lists everyone, view only: ?q= searches email, name and business.
func (h *AdminHandler) users(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	search := strings.TrimSpace(r.URL.Query().Get("q"))
	// Postgres refuses invalid UTF-8 and NUL bytes.
	search = strings.ReplaceAll(strings.ToValidUTF8(search, ""), "\x00", "")
	if utf8.RuneCountInString(search) > 120 {
		search = string([]rune(search)[:120])
	}
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	page = min(max(page, 1), 10000)

	view := render.AdminUsersView{Search: search}
	users, more, err := h.Admin.Users(r.Context(), search, page)
	if err != nil {
		log.Println("❌ admin users:", err)
		view.Error = "Users can't be loaded right now. Try again in a minute."
	}
	now := time.Now().In(h.Loc)
	for _, u := range users {
		row := render.AdminUserRow{
			Email: u.Email, Name: u.FullName, Business: u.Business, Role: u.Role,
			Joined: adminWhen(u.CreatedAt, now, h.Loc), SignedIn: u.Verified,
		}
		if u.Business != "" {
			row.Stage = adminStageLabel(domain.AdminBusiness{Sub: u.Sub}.Stage(now))
		}
		view.Users = append(view.Users, row)
	}
	link := func(p int) string {
		q := url.Values{"page": {strconv.Itoa(p)}}
		if search != "" {
			q.Set("q", search)
		}
		return "/admin/users?" + q.Encode()
	}
	if page > 1 {
		view.Previous = link(page - 1)
	}
	if more {
		view.Next = link(page + 1)
	}

	w.Header().Set("Cache-Control", "no-store")
	data := &render.RenderData{Title: "Users", Page: "admin_users", Account: accountBar(acct), AdminUsers: view}
	data.Auth.UserEmail = acct.User.Email
	h.Renderer.OK(w, "admin_users", data)
}
