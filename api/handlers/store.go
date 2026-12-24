package handlers

import (
	"errors"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
)

// StoreHandler serves store login: the PIN pad on a store device, signing
// in and out, a staff member changing their own PIN, and (for owners and
// admins) setting up devices and PINs.
type StoreHandler struct {
	Renderer *render.Renderer
	Store    *services.StoreService
	Sessions *services.OnboardingService
	Secure   bool
	Location *time.Location
}

func NewStoreHandler(r *render.Renderer, store *services.StoreService, sessions *services.OnboardingService, secure bool, loc *time.Location) *StoreHandler {
	if loc == nil {
		loc = time.UTC
	}
	return &StoreHandler{Renderer: r, Store: store, Sessions: sessions, Secure: secure, Location: loc}
}

var storeNotices = map[string]string{
	"timeout": "You were signed out after 2 minutes without activity.",
	"bye":     "Signed out. See you next time!",
	"ready":   "This device is now your store login. Staff tap their PIN to start.",
	"pin_set": "PIN saved.",
	"pin_off": "PIN removed. They can't use the store login until a new PIN is set.",
	"removed": "Device removed. It shows the sign-in page again.",
	"changed": "Your new PIN is saved.",
}

var storeErrors = map[string]string{
	"wrong":     "That PIN didn't match. Try again.",
	"locked":    "Too many tries. PIN entry opens again in a minute.",
	"nodevice":  "This device isn't set up as a store login.",
	"off":       "Store login isn't available yet.",
	"taken":     "Another staff member already uses that PIN. Choose a different one.",
	"missing":   "That staff member or device was not found.",
	"failed":    "That didn't work. Please try again.",
	"current":   "Your current PIN didn't match.",
	"mismatch":  "The new PINs didn't match.",
	"forbidden": "Only owners and admins can set up the store login.",
}

func (h *StoreHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Pattern == "GET /store":
		h.pad(w, r)
	case r.Pattern == "POST /store/signin":
		h.signIn(w, r)
	case r.Pattern == "POST /store/signout":
		h.signOut(w, r)
	case r.Pattern == "GET /store/pin" || r.Pattern == "POST /store/pin":
		h.changePIN(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (h *StoreHandler) message(r *http.Request) (notice, problem string) {
	q := r.URL.Query()
	return storeNotices[q.Get("msg")], storeErrors[q.Get("err")]
}

// pad is the PIN pad. It works without a session; a signed-in staff member
// goes straight to My Day.
func (h *StoreHandler) pad(w http.ResponseWriter, r *http.Request) {
	if _, ok := storeAccountFrom(r); ok {
		http.Redirect(w, r, "/myday", http.StatusSeeOther)
		return
	}
	view := render.StoreView{PINLength: services.StorePINLen}
	view.Notice, view.Error = h.message(r)
	switch {
	case h.Store == nil || !h.Store.Configured():
		view.Off = true
	default:
		c, err := r.Cookie(StoreDeviceCookie)
		if err != nil {
			view.NoDevice = true
			break
		}
		device, business, err := h.Store.Device(r.Context(), c.Value)
		switch {
		case errors.Is(err, services.ErrNoStoreDevice):
			clearCookie(w, StoreDeviceCookie, h.Secure)
			view.NoDevice = true
		case err != nil:
			log.Println("❌ store pad:", err)
			serviceUnavailable(w, r)
			return
		default:
			view.Business, view.DeviceName = business, device.Name
			if device.LockedUntil != nil && device.LockedUntil.After(time.Now()) {
				view.LockedSeconds = int(time.Until(*device.LockedUntil).Seconds()) + 1
				view.Error = storeErrors["locked"]
			}
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Robots-Tag", "noindex")
	h.Renderer.Render(w, "store_pad", &render.RenderData{Title: "Store login", Page: "store", Store: &view})
}

func (h *StoreHandler) signIn(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form submission.", http.StatusBadRequest)
		return
	}
	if h.Store == nil || !h.Store.Configured() {
		http.Redirect(w, r, "/store?err=off", http.StatusSeeOther)
		return
	}
	c, err := r.Cookie(StoreDeviceCookie)
	if err != nil {
		http.Redirect(w, r, "/store?err=nodevice", http.StatusSeeOther)
		return
	}
	device, _, err := h.Store.Device(r.Context(), c.Value)
	if err != nil {
		if !errors.Is(err, services.ErrNoStoreDevice) {
			log.Println("❌ store sign-in device:", err)
		}
		http.Redirect(w, r, "/store?err=nodevice", http.StatusSeeOther)
		return
	}
	token, _, err := h.Store.SignIn(r.Context(), device, r.PostForm.Get("pin"))
	var locked services.ErrStoreLocked
	switch {
	case err == nil:
		http.SetCookie(w, &http.Cookie{Name: StoreSessionCookie, Value: token, Path: "/",
			HttpOnly: true, Secure: h.Secure, SameSite: http.SameSiteLaxMode})
		http.Redirect(w, r, "/myday?msg=store_hi", http.StatusSeeOther)
	case errors.As(err, &locked):
		http.Redirect(w, r, "/store?err=locked", http.StatusSeeOther)
	case errors.Is(err, services.ErrWrongPIN):
		http.Redirect(w, r, "/store?err=wrong", http.StatusSeeOther)
	case errors.Is(err, services.ErrNoStoreDevice):
		http.Redirect(w, r, "/store?err=nodevice", http.StatusSeeOther)
	default:
		log.Println("❌ store sign-in:", err)
		http.Redirect(w, r, "/store?err=failed", http.StatusSeeOther)
	}
}

func (h *StoreHandler) signOut(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(StoreSessionCookie); err == nil && h.Store != nil {
		if err := h.Store.SignOut(r.Context(), c.Value); err != nil {
			log.Println("⚠️ store sign-out:", err)
		}
	}
	clearCookie(w, StoreSessionCookie, h.Secure)
	msg := "bye"
	if r.FormValue("idle") == "1" {
		msg = "timeout"
	}
	http.Redirect(w, r, "/store?msg="+msg, http.StatusSeeOther)
}

// changePIN lets a staff member signed in with their PIN choose a new one.
func (h *StoreHandler) changePIN(w http.ResponseWriter, r *http.Request) {
	acct, ok := storeAccountFrom(r)
	if !ok {
		http.Redirect(w, r, "/store", http.StatusSeeOther)
		return
	}
	view := render.StoreView{PINLength: services.StorePINLen, Business: acct.Workspace.Name}
	status := http.StatusOK
	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Invalid form submission.", http.StatusBadRequest)
			return
		}
		current, next, again := r.PostForm.Get("current"), r.PostForm.Get("pin"), r.PostForm.Get("again")
		var pinErr services.PINError
		err := errors.New("mismatch")
		if next == again {
			err = h.Store.ChangeOwnPIN(r.Context(), acct, current, next)
		}
		switch {
		case err == nil:
			http.Redirect(w, r, "/myday?msg=store_pin", http.StatusSeeOther)
			return
		case next != again:
			view.Error = storeErrors["mismatch"]
		case errors.Is(err, services.ErrWrongPIN):
			view.Error = storeErrors["current"]
		case errors.Is(err, services.ErrPINTaken):
			view.Error = "Choose a different PIN."
		case errors.As(err, &pinErr):
			view.Error = string(pinErr)
		default:
			log.Println("❌ change store pin:", err)
			view.Error = storeErrors["failed"]
		}
		status = http.StatusUnprocessableEntity
	}
	w.Header().Set("Cache-Control", "no-store")
	h.Renderer.RenderStatus(w, status, "store_pin", &render.RenderData{Title: "Change your PIN", Page: "store",
		Account: accountFor(r), Store: &view})
}

// StoreSetupHandler is the owner's page for store login: set up this device,
// remove devices and set staff PINs. Wrap it with protect.
type StoreSetupHandler struct{ *StoreHandler }

func (h StoreSetupHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	acct, ok := AccountFrom(r.Context())
	if ok && !acct.CanManageTeam() {
		http.Redirect(w, r, "/dashboard?err=forbidden", http.StatusSeeOther)
		return
	}
	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Invalid form submission.", http.StatusBadRequest)
			return
		}
	}
	switch r.Pattern {
	case "GET /store/setup":
		h.show(w, r)
	case "POST /store/setup":
		h.register(w, r)
	case "POST /store/devices/{id}/remove":
		id, _ := strconv.Atoi(r.PathValue("id"))
		err := h.Store.RevokeDevice(r.Context(), workspaceID(r), id)
		h.done(w, r, err, "removed")
	case "POST /store/pins/{staff}":
		id, _ := strconv.Atoi(r.PathValue("staff"))
		pin := r.PostForm.Get("pin")
		if r.PostForm.Get("clear") != "" {
			pin = ""
		}
		err := h.Store.SetPIN(r.Context(), workspaceID(r), id, pin)
		msg := "pin_set"
		if pin == "" {
			msg = "pin_off"
		}
		h.done(w, r, err, msg)
	default:
		http.NotFound(w, r)
	}
}

func (h StoreSetupHandler) done(w http.ResponseWriter, r *http.Request, err error, msg string) {
	var pinErr services.PINError
	switch {
	case err == nil:
		http.Redirect(w, r, "/store/setup?msg="+msg, http.StatusSeeOther)
	case errors.As(err, &pinErr):
		http.Redirect(w, r, "/store/setup?err=pin&why="+url.QueryEscape(string(pinErr)), http.StatusSeeOther)
	case errors.Is(err, services.ErrPINTaken):
		http.Redirect(w, r, "/store/setup?err=taken", http.StatusSeeOther)
	case errors.Is(err, services.ErrStaffNotFound), errors.Is(err, services.ErrNoStoreDevice):
		http.Redirect(w, r, "/store/setup?err=missing", http.StatusSeeOther)
	case errors.Is(err, services.ErrStoreNotConfigured):
		http.Redirect(w, r, "/store/setup?err=off", http.StatusSeeOther)
	default:
		log.Println("❌ store setup:", err)
		http.Redirect(w, r, "/store/setup?err=failed", http.StatusSeeOther)
	}
}

func (h StoreSetupHandler) show(w http.ResponseWriter, r *http.Request) {
	view := render.StoreView{PINLength: services.StorePINLen, Off: !h.Store.Configured()}
	view.Notice, view.Error = h.message(r)
	if r.URL.Query().Get("err") == "pin" {
		// Only show reasons CheckNewPIN gives, never text from the URL.
		view.Error = "Use 4 digits."
		if why := r.URL.Query().Get("why"); why != "" && services.CheckNewPIN("") != nil {
			for _, pin := range []string{"1", "1111", "1234"} {
				if e := services.CheckNewPIN(pin); e != nil && e.Error() == why {
					view.Error = why
				}
			}
		}
	}
	if c, err := r.Cookie(StoreDeviceCookie); err == nil {
		if d, _, err := h.Store.Device(r.Context(), c.Value); err == nil {
			view.ThisDevice = d.ID
		}
	}
	ws := workspaceID(r)
	devices, err := h.Store.Devices(r.Context(), ws)
	if err == nil {
		var staff []render.StoreStaffRow
		pins, perr := h.Store.PINStaff(r.Context(), ws)
		err = perr
		for _, p := range pins {
			staff = append(staff, render.StoreStaffRow{ID: p.ID, Name: p.Name, HasPIN: p.HasPIN})
		}
		view.Staff = staff
	}
	if err != nil {
		log.Println("❌ store setup page:", err)
		view.Error = storeErrors["failed"]
	}
	loc := h.Location
	for _, d := range devices {
		row := render.StoreDeviceRow{ID: d.ID, Name: d.Name, This: d.ID == view.ThisDevice,
			Added: d.CreatedAt.In(loc).Format("Jan 2, 2006")}
		if d.LastUsedAt != nil {
			row.LastUsed = d.LastUsedAt.In(loc).Format("Jan 2, 3:04 PM")
		}
		view.Devices = append(view.Devices, row)
	}
	w.Header().Set("Cache-Control", "private, no-store")
	h.Renderer.Render(w, "store_setup", &render.RenderData{Title: "Store login", Page: "store_setup",
		Account: accountFor(r), Store: &view})
}

// register makes this browser a store device. The owner is signed out here
// so the shared device never stays signed in as them.
func (h StoreSetupHandler) register(w http.ResponseWriter, r *http.Request) {
	acct, _ := AccountFrom(r.Context())
	token, err := h.Store.RegisterDevice(r.Context(), acct, r.PostForm.Get("name"))
	if err != nil {
		h.done(w, r, err, "")
		return
	}
	http.SetCookie(w, &http.Cookie{Name: StoreDeviceCookie, Value: token, Path: "/",
		MaxAge: cookieMaxAge, HttpOnly: true, Secure: h.Secure, SameSite: http.SameSiteLaxMode})
	if c, err := r.Cookie(SessionCookie); err == nil && h.Sessions != nil {
		if err := h.Sessions.SignOut(r.Context(), c.Value); err != nil {
			log.Println("⚠️ store setup sign-out:", err)
		}
	}
	clearCookie(w, SessionCookie, h.Secure)
	http.Redirect(w, r, "/store?msg=ready", http.StatusSeeOther)
}
