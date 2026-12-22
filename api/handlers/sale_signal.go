package handlers

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// The sale signal (#1192 WP05) is how the receipt knows that this sign-in
// has just rung up this order. The receipt has one address for checkout and
// for order history, so the order's age and paid state can't tell them
// apart: another cashier opening history would hear a false confirmation.
//
// Checkout sets a short-lived cookie scoped to that one receipt address and
// signed with the sign-in's own session token, over the workspace, person,
// order and expiry. The first receipt view clears it. It needs no server key
// and no table, and works on any instance. Setting it can't fail a sale.
const saleSignalCookie = "aum_sold"

// justSoldWindow is how long after checkout the signal stays good: enough
// for the redirect to the receipt on a slow connection.
const justSoldWindow = 2 * time.Minute

func saleReceiptPath(orderID int) string {
	return fmt.Sprintf("/orders/%d/receipt", orderID)
}

// saleSignalMAC signs one sale for the sign-in making the request. It is
// empty when the request carries no session, and then there is no signal.
func saleSignalMAC(r *http.Request, workspace, user, orderID int, expires int64) []byte {
	session, err := r.Cookie(SessionCookie)
	if err != nil || session.Value == "" {
		return nil
	}
	m := hmac.New(sha256.New, []byte(session.Value))
	fmt.Fprintf(m, "%s:%d:%d:%d:%d", saleSignalCookie, workspace, user, orderID, expires)
	return m.Sum(nil)
}

// setSaleSignal marks the order this request has just committed and paid.
func setSaleSignal(w http.ResponseWriter, r *http.Request, workspace, user, orderID int, now time.Time) {
	expires := now.Add(justSoldWindow).Unix()
	mac := saleSignalMAC(r, workspace, user, orderID, expires)
	if mac == nil {
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:  saleSignalCookie,
		Value: strconv.FormatInt(expires, 10) + "." + base64.RawURLEncoding.EncodeToString(mac),
		Path:  saleReceiptPath(orderID), MaxAge: int(justSoldWindow / time.Second),
		HttpOnly: true, Secure: planCookieSecure(r), SameSite: http.SameSiteLaxMode,
	})
}

// takeSaleSignal reports whether this request carries a good signal for the
// order, and clears it either way, so it counts once.
func takeSaleSignal(w http.ResponseWriter, r *http.Request, workspace, user, orderID int, now time.Time) bool {
	c, err := r.Cookie(saleSignalCookie)
	if err != nil {
		return false
	}
	http.SetCookie(w, &http.Cookie{
		Name: saleSignalCookie, Path: saleReceiptPath(orderID), MaxAge: -1,
		HttpOnly: true, Secure: planCookieSecure(r), SameSite: http.SameSiteLaxMode,
	})
	at, signature, ok := strings.Cut(c.Value, ".")
	if !ok {
		return false
	}
	expires, err := strconv.ParseInt(at, 10, 64)
	if err != nil || now.Unix() >= expires {
		return false
	}
	got, err := base64.RawURLEncoding.DecodeString(signature)
	want := saleSignalMAC(r, workspace, user, orderID, expires)
	return err == nil && want != nil && hmac.Equal(got, want)
}
