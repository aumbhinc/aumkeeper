package handlers

import (
	"errors"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
)

// Team page messages, selected by ?msg= / ?err= codes so the page never
// echoes arbitrary query text.
var (
	teamNotices = map[string]string{
		"sent":    "Invitation sent.",
		"revoked": "Invitation cancelled.",
		"removed": "Person removed. They no longer have access.",
		"changed": "Role updated.",
	}
	teamErrors = map[string]string{
		"email":     "Enter a valid email address.",
		"role":      "Choose a role.",
		"member":    "That person already belongs to a workspace.",
		"forbidden": "Only owners and admins can invite or remove people.",
		"owneronly": "Only the owner can invite or cancel admins and accountants.",
		"justsent":  "That invitation was just sent, or is being sent now, so it wasn't sent twice. To send it again, wait a minute.",
		"elsewhere": "That email already belongs to a business on AumKeeper. For now an email address can belong to one business only, so ask your accountant for another address to use with yours. If they are on your team already, remove them first.",
		"limit":     "You have too many pending invitations. Cancel some first.",
		"mail":      "We could not send the invitation email. Please try again in a few minutes.",
		"unsure":    "We couldn't confirm that the invitation email went out. If it doesn't arrive in a few minutes, invite them again.",
		"notfound":  "That invitation no longer exists.",
		"failed":    "Something went wrong. Please try again.",
		"nomember":  "That person is no longer on your team.",
		"nochange":  "You don't have permission to change that person.",
	}
)

// TeamHandler serves the team page and invitation acceptance:
//
//	GET  /team         members and pending invitations (signed in)
//	POST /team/invite  email, role → send an invitation (owners, admins)
//	POST /team/revoke  id → cancel a pending invitation (owners, admins)
//	POST /team/remove  user → remove someone (owners; admins for members)
//	POST /team/role    user, role → give another role (owner)
//	GET  /invite       invitation confirm page (public; does not use it)
//	POST /invite       accept: join the workspace and sign in (public)
//
// Mount /team and /team/ behind RequireWorkspace, and /invite without it.
type TeamHandler struct {
	Renderer *render.Renderer
	Service  *services.TeamService // nil when no database is configured
	BaseURL  string
	Dev      bool
}

func NewTeamHandler(r *render.Renderer, svc *services.TeamService, baseURL string, dev bool) *TeamHandler {
	return &TeamHandler{Renderer: r, Service: svc, BaseURL: strings.TrimRight(baseURL, "/"), Dev: dev}
}

func (h *TeamHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h.Service == nil {
		http.Error(w, "DB not configured", http.StatusServiceUnavailable)
		return
	}
	type route struct{ method, path string }
	routes := map[route]http.HandlerFunc{
		{http.MethodGet, "/team"}:         h.show,
		{http.MethodPost, "/team/invite"}: h.invite,
		{http.MethodPost, "/team/revoke"}: h.revoke,
		{http.MethodPost, "/team/remove"}: h.remove,
		{http.MethodPost, "/team/role"}:   h.role,
		{http.MethodGet, "/invite"}:       h.confirm,
		{http.MethodPost, "/invite"}:      h.accept,
	}
	if fn, ok := routes[route{r.Method, r.URL.Path}]; ok {
		fn(w, r)
		return
	}
	for k := range routes {
		if k.path == r.URL.Path {
			http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
			return
		}
	}
	http.NotFound(w, r)
}

func (h *TeamHandler) show(w http.ResponseWriter, r *http.Request) {
	acct, ok := AccountFrom(r.Context())
	if !ok {
		homeWith(w, r, "signin")
		return
	}
	q := r.URL.Query()
	view := render.TeamView{
		Notice:     teamNotices[q.Get("msg")],
		Error:      teamErrors[q.Get("err")],
		CanManage:  acct.CanManageTeam(),
		Roles:      services.InviteRolesFor(acct),
		IsOwner:    acct.Role == domain.RoleOwner,
		InviteRole: domain.RoleMember,
		// Roles are what this person may invite, so only an owner reads
		// what an accountant would see.
		AccountantSees: services.AccountantSees,
	}
	if e, err := services.NormalizeEmail(q.Get("email")); err == nil && view.Error != "" {
		view.InviteEmail = e
	}
	if role := q.Get("role"); role != "" && slices.Contains(view.Roles, role) {
		view.InviteRole = role
	}

	members, invites, err := h.Service.Team(r.Context(), acct)
	if err != nil {
		log.Println("❌ team page error:", err)
		view.Error = teamErrors["failed"]
	}
	for _, m := range members {
		name := m.FullName
		if name == "" {
			name = m.Email
		}
		you := m.UserID == acct.User.ID
		other := !you && m.Role != domain.RoleOwner
		view.Members = append(view.Members, render.TeamMember{
			ID: m.UserID, Name: name, Email: m.Email, Role: m.Role, You: you,
			CanRemove:     other && (view.IsOwner || (view.CanManage && m.Role == domain.RoleMember)),
			CanChangeRole: other && view.IsOwner && m.Role != domain.RoleAccountant, // the page swaps admin and member
		})
	}
	for _, i := range invites {
		view.Invites = append(view.Invites, render.TeamInvite{
			ID: i.ID, Email: i.Email, Role: i.Role, InvitedBy: i.InvitedBy,
			ExpiresOn: i.ExpiresAt.Format("Jan 2"),
		})
	}

	h.Renderer.OK(w, "team", &render.RenderData{
		Title:   "Team",
		Page:    "team",
		Account: accountBar(acct),
		Auth:    render.AuthView{UserEmail: acct.User.Email},
		Team:    view,
	})
}

func (h *TeamHandler) invite(w http.ResponseWriter, r *http.Request) {
	acct, ok := AccountFrom(r.Context())
	if !ok {
		homeWith(w, r, "signin")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	_ = r.ParseForm()
	email, role := r.PostFormValue("email"), r.PostFormValue("role")
	// Say "not allowed" before any setup problem, so a member isn't told
	// email is down when they couldn't invite anyway.
	if !acct.CanManageTeam() {
		h.back(w, r, "", "forbidden", "", "")
		return
	}

	base, ok := publicURL(h.BaseURL, h.Dev, r, "/invite")
	if !ok {
		log.Println("❌ BASE_URL is not set; cannot build invitation links")
		h.back(w, r, "", "mail", email, role)
		return
	}

	err := h.Service.Invite(r.Context(), acct, email, role, base)
	switch {
	case err == nil:
		log.Printf("✉️ user id=%d invited someone to workspace id=%d", acct.User.ID, acct.Workspace.ID)
		h.back(w, r, "sent", "", "", "")
	case errors.Is(err, services.ErrForbidden):
		h.back(w, r, "", "forbidden", "", "")
	case errors.Is(err, services.ErrInvalidEmail):
		h.back(w, r, "", "email", email, role)
	case errors.Is(err, services.ErrInvalidRole):
		h.back(w, r, "", "role", email, role)
	case errors.Is(err, services.ErrOwnerOnly):
		h.back(w, r, "", "owneronly", email, "")
	case errors.Is(err, services.ErrAlreadyMember):
		code := "member"
		if role == domain.RoleAccountant {
			code = "elsewhere"
		}
		h.back(w, r, "", code, email, role)
	case errors.Is(err, services.ErrInviteJustSent):
		h.back(w, r, "", "justsent", "", "")
	case errors.Is(err, services.ErrInviteUnconfirmed):
		h.back(w, r, "", "unsure", "", "")
	case errors.Is(err, services.ErrTooManyInvites):
		h.back(w, r, "", "limit", email, role)
	case errors.Is(err, services.ErrMailUnavailable):
		h.back(w, r, "", "mail", email, role)
	default:
		log.Println("❌ invite error:", err)
		h.back(w, r, "", "failed", email, role)
	}
}

func (h *TeamHandler) revoke(w http.ResponseWriter, r *http.Request) {
	acct, ok := AccountFrom(r.Context())
	if !ok {
		homeWith(w, r, "signin")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<10)
	_ = r.ParseForm()
	id, _ := strconv.Atoi(r.PostFormValue("id"))

	switch err := h.Service.Revoke(r.Context(), acct, id); {
	case err == nil:
		h.back(w, r, "revoked", "", "", "")
	case errors.Is(err, services.ErrForbidden):
		h.back(w, r, "", "forbidden", "", "")
	case errors.Is(err, services.ErrOwnerOnly):
		h.back(w, r, "", "owneronly", "", "")
	case errors.Is(err, services.ErrInviteNotFound):
		h.back(w, r, "", "notfound", "", "")
	default:
		log.Println("❌ revoke invite error:", err)
		h.back(w, r, "", "failed", "", "")
	}
}

func (h *TeamHandler) remove(w http.ResponseWriter, r *http.Request) {
	h.changeMember(w, r, "removed", func(acct domain.Account, userID int) error {
		return h.Service.RemoveMember(r.Context(), acct, userID)
	})
}

func (h *TeamHandler) role(w http.ResponseWriter, r *http.Request) {
	h.changeMember(w, r, "changed", func(acct domain.Account, userID int) error {
		return h.Service.SetMemberRole(r.Context(), acct, userID, r.PostFormValue("role"))
	})
}

func (h *TeamHandler) changeMember(w http.ResponseWriter, r *http.Request, done string, change func(domain.Account, int) error) {
	acct, ok := AccountFrom(r.Context())
	if !ok {
		homeWith(w, r, "signin")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<10)
	_ = r.ParseForm()
	userID, _ := strconv.Atoi(r.PostFormValue("user"))

	switch err := change(acct, userID); {
	case err == nil:
		log.Printf("👥 user id=%d %s member id=%d in workspace id=%d", acct.User.ID, done, userID, acct.Workspace.ID)
		h.back(w, r, done, "", "", "")
	case errors.Is(err, services.ErrForbidden):
		h.back(w, r, "", "forbidden", "", "")
	case errors.Is(err, services.ErrInvalidRole):
		h.back(w, r, "", "role", "", "")
	case errors.Is(err, services.ErrMemberNotFound):
		h.back(w, r, "", "nomember", "", "")
	case errors.Is(err, services.ErrMemberChange):
		h.back(w, r, "", "nochange", "", "")
	default:
		log.Println("❌ change member error:", err)
		h.back(w, r, "", "failed", "", "")
	}
}

// back redirects to the team page with a message, keeping the invite
// form's values after an error.
func (h *TeamHandler) back(w http.ResponseWriter, r *http.Request, msg, errCode, email, role string) {
	q := url.Values{}
	if msg != "" {
		q.Set("msg", msg)
	}
	if errCode != "" {
		q.Set("err", errCode)
		if e, err := services.NormalizeEmail(email); err == nil {
			q.Set("email", e)
		}
		if role == domain.RoleAdmin || role == domain.RoleAccountant {
			q.Set("role", role)
		}
	}
	target := "/team"
	if len(q) > 0 {
		target += "?" + q.Encode()
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

// confirm shows the invitation with a Join button. Opening the link alone
// does not use it (mail scanners open links).
func (h *TeamHandler) confirm(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Referrer-Policy", "strict-origin")
	w.Header().Set("Cache-Control", "no-store")

	token := r.URL.Query().Get("token")
	inv, workspace, err := h.Service.InviteDetails(r.Context(), token)
	if err != nil {
		if !errors.Is(err, services.ErrInviteInvalid) {
			log.Println("❌ invite lookup error:", err)
		}
		h.renderAccept(w, http.StatusBadRequest, render.TeamView{
			Error: "This invitation is invalid, expired or already used.",
		})
		return
	}
	view := render.TeamView{
		Token:         token,
		WorkspaceName: workspace,
		InvitedEmail:  inv.Email,
		InvitedRole:   inv.Role,
		InvitedBy:     inv.InvitedBy,
	}
	if inv.Role == domain.RoleAccountant {
		view.AccountantSees = services.AccountantSees
	}
	h.renderAccept(w, http.StatusOK, view)
}

func (h *TeamHandler) accept(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Referrer-Policy", "strict-origin")
	w.Header().Set("Cache-Control", "no-store")
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	_ = r.ParseForm()

	session, acct, err := h.Service.Accept(r.Context(), r.PostFormValue("token"))
	switch {
	case err == nil:
	case errors.Is(err, services.ErrAlreadyMember):
		h.renderAccept(w, http.StatusConflict, render.TeamView{
			Error: "This email already belongs to a workspace, so it cannot join another one yet. Ask whoever invited you to use a different email.",
		})
		return
	default:
		if !errors.Is(err, services.ErrInviteInvalid) {
			log.Println("❌ accept invite error:", err)
		}
		h.renderAccept(w, http.StatusBadRequest, render.TeamView{
			Error: "This invitation is invalid, expired or already used.",
		})
		return
	}

	setSessionCookie(w, session, secureCookies(h.BaseURL, h.Dev))
	log.Printf("🤝 user id=%d joined workspace id=%d", acct.User.ID, acct.Workspace.ID)
	// Owners and admins start on the dashboard, where the team is set up.
	// An accountant starts on the reports, everyone else on their own day:
	// the first thing they can act on.
	if acct.IsAccountant() {
		http.Redirect(w, r, AccountantHome, http.StatusSeeOther)
		return
	}
	if acct.CanManageTeam() {
		http.Redirect(w, r, "/dashboard?joined=1", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/myday?msg=joined", http.StatusSeeOther)
}

func (h *TeamHandler) renderAccept(w http.ResponseWriter, status int, view render.TeamView) {
	h.Renderer.RenderStatus(w, status, "invite_accept", &render.RenderData{
		Title: "Join workspace",
		Page:  "invite",
		Team:  view,
	})
}
