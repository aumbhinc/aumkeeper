package repository

import (
	"context"
	"errors"
	"fmt"
	"net/mail"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// GuestPickup is a trusted server-side command, not an HTTP request model.
// The expected total must come from a confirmed checkout quote.
type GuestPickup struct {
	WorkspaceID   int
	Slug          string
	Name          string
	Email         string
	Phone         string
	Token         string
	ExpectedCents int64
	ExpectedTax   int64
	UnitPrices    []int64
	Items         []domain.OrderItem
	// Caps limits how many online orders are placed per hour. The zero
	// value places no limit.
	Caps GuestOrderCaps
	// Now is the submission time for the pickup hours check and the order
	// date; zero means time.Now(). Tests freeze it.
	Now time.Time
	// SlotStart is the pickup time the customer chose. Required when the
	// store schedules pickup (#531), ignored otherwise.
	SlotStart time.Time
	// Note is the customer's optional note for the store (#1302), already
	// checked to be one line of at most 200 characters.
	Note string
}

// MaxCheckoutNote is the longest note a customer can leave at checkout.
const MaxCheckoutNote = 200

// ErrCheckoutNote refuses a checkout note longer than MaxCheckoutNote or
// spread over several lines (#1302).
var ErrCheckoutNote = errors.New("checkout note must be one line of at most 200 characters")

// ValidCheckoutNote reports whether note can go on an order: one line, no
// control characters, at most MaxCheckoutNote characters. The note goes
// into the owner's plain-text email and the pickup task, where a line break
// could pass for a line of its own.
func ValidCheckoutNote(note string) bool {
	return utf8.RuneCountInString(note) <= MaxCheckoutNote && !HasUnsafeText(note)
}

// HasUnsafeText reports whether s holds a character that can make text a
// customer typed read differently from what they typed, in the owner's
// plain-text email or a task: a control character, a line or paragraph
// separator (U+2028, U+2029), or a bidirectional embedding, override or
// isolate (U+202A–U+202E, U+2066–U+2069) (#1322). Zero-width joiners stay
// allowed, because emoji use them. Direction marks are removed by
// StripDirectionMarks first, not refused.
func HasUnsafeText(s string) bool {
	return strings.IndexFunc(s, unsafeTextRune) >= 0
}

// StripDirectionMarks removes the invisible direction marks U+200E, U+200F
// and U+061C. Some Arabic and Hebrew keyboards and pasted contacts add them
// without the customer knowing, so checkout removes them rather than
// refusing a name it can't show the reason for (#1322).
func StripDirectionMarks(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\u200e' || r == '\u200f' || r == '\u061c' {
			return -1
		}
		return r
	}, s)
}

// taskCustomerNote is how the customer's note reads on the pickup task. The
// task joins its parts with " · ", so inside the quotes only ordinary text
// is kept (see taskNoteRune). A note such as `x" · Paid online · $0.00 due`
// then can't close its quotes or pass for a part AumKeeper wrote (#1326).
// The order keeps the note as the customer typed it.
func taskCustomerNote(note string) string {
	return `Customer note: "` + strings.Map(taskNoteRune, note) + `"`
}

// taskNoteRune keeps letters, marks, digits, currency signs, emoji and plain
// punctuation, writes any double quote as an apostrophe and any other space
// as a space, and turns every other symbol into "-". It lists what is kept,
// not what is refused, because too many characters look like the task's dot.
func taskNoteRune(r rune) rune {
	switch {
	case strings.ContainsRune("\"\u201c\u201d\u201e\u201f\u00ab\u00bb\u2018\u2019\u02ba\u02ee", r):
		return '\''
	case r == '\ua78f', r == '\u318d', r == '\u119e', r == '\u1427':
		return '-' // letters drawn as a middle dot
	case r == '\u200c', r == '\u200d':
		return r // joiners, used by emoji and several scripts
	case unicode.Is(unicode.Cf, r):
		return -1 // other invisible characters
	case unicode.IsSpace(r):
		return ' '
	case unicode.IsLetter(r), unicode.IsMark(r), unicode.IsDigit(r), unicode.Is(unicode.Sc, r),
		strings.ContainsRune(".,!?'-()/:;&+#%@*=_<>\u00bf\u00a1\u00b0\u3001\u3002\uff0c\uff01\uff1f\u060c\u061f", r):
		return r
	case r >= 0x1f650 && r <= 0x1f67f, r >= 0x1f700 && r <= 0x1f7df:
		return '-' // ornamental quotes and small circles
	case r >= 0x1f300 && r <= 0x1faff, r >= 0x2600 && r <= 0x26a9, r == 0x2764:
		return r // emoji
	}
	return '-'
}

func unsafeTextRune(r rune) bool {
	switch {
	case unicode.IsControl(r), r == '\u2028', r == '\u2029':
		return true
	case r >= '\u202a' && r <= '\u202e', r >= '\u2066' && r <= '\u2069':
		return true
	}
	return false
}

// GuestOrderCaps limits online pickup orders over the last hour, counting
// orders actually placed (repeated submits of one checkout and refused
// attempts do not count). Zero means no limit.
type GuestOrderCaps struct {
	// PerStorePerHour is the most orders one store takes in an hour, so
	// fake orders cannot hold all of its stock.
	PerStorePerHour int
	// PerEmailPerHour is the most orders one email address places in an
	// hour across every store, so checkout cannot be used to send
	// confirmation emails to any address in bulk.
	PerEmailPerHour int
}

var ErrGuestPickup = errors.New("invalid guest pickup")
var ErrQuoteChanged = errors.New("checkout total changed")

// ErrStoreOrderLimit and ErrEmailOrderLimit mean a cap in GuestOrderCaps was
// reached. No order was placed and no stock was held.
var (
	ErrStoreOrderLimit = errors.New("store online order limit reached")
	ErrEmailOrderLimit = errors.New("email online order limit reached")
)

func (g GuestPickup) validate() error {
	if !ValidCheckoutNote(g.Note) {
		return ErrCheckoutNote
	}
	addr, err := mail.ParseAddress(g.Email)
	if g.WorkspaceID <= 0 || g.Slug == "" || len(g.Token) < 32 || len(g.Token) > 64 ||
		strings.TrimSpace(g.Name) == "" || utf8.RuneCountInString(g.Name) > 100 ||
		HasUnsafeText(g.Name) || HasUnsafeText(g.Phone) ||
		err != nil || addr.Address != g.Email || len(g.Email) > 254 ||
		strings.TrimSpace(g.Phone) == "" || len(g.Phone) > 40 ||
		g.ExpectedCents < 0 || g.ExpectedCents > 999999999999 || g.ExpectedTax < 0 || g.ExpectedTax > g.ExpectedCents || len(g.UnitPrices) != len(g.Items) || len(g.Items) == 0 || len(g.Items) > 50 {
		return ErrGuestPickup
	}
	seen := map[int]bool{}
	var subtotal int64
	for i, item := range g.Items {
		if g.UnitPrices[i] < 0 || g.UnitPrices[i] > 999999999999 || item.ProductID <= 0 || item.Quantity < 1 || item.Quantity > 100 || item.PackID != 0 || seen[item.ProductID] {
			return ErrGuestPickup
		}
		seen[item.ProductID] = true
		subtotal += g.UnitPrices[i] * int64(item.Quantity)
	}
	if subtotal != g.ExpectedCents-g.ExpectedTax {
		return ErrGuestPickup
	}
	return nil
}

// CreateGuestPickup creates an open unpaid order and its fulfillment task in
// one transaction. It reuses eligible online guests with the same email.
func CreateGuestPickup(ctx context.Context, db interface {
	Begin(context.Context) (pgx.Tx, error)
}, g GuestPickup) (domain.Order, error) {
	g.Name = strings.TrimSpace(StripDirectionMarks(g.Name))
	g.Email = strings.TrimSpace(g.Email)
	g.Phone = strings.TrimSpace(StripDirectionMarks(g.Phone))
	g.Note = strings.TrimSpace(StripDirectionMarks(g.Note))
	if err := g.validate(); err != nil {
		return domain.Order{}, err
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return domain.Order{}, err
	}
	defer tx.Rollback(ctx)
	var workspace int
	if err := tx.QueryRow(ctx, `SELECT id FROM workspaces WHERE id=$1 FOR UPDATE`, g.WorkspaceID).Scan(&workspace); err != nil {
		return domain.Order{}, err
	}
	var existing int
	err = tx.QueryRow(ctx, `SELECT id FROM orders WHERE workspace_id=$1 AND client_token=$2`, g.WorkspaceID, g.Token).Scan(&existing)
	if err == nil {
		return domain.Order{}, &ErrAlreadyPlaced{ID: existing}
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return domain.Order{}, err
	}
	// Lock the public settings while creating the order and its snapshot.
	// Never read the workspace address or other private onboarding fields.
	store, err := scanStorefront(tx.QueryRow(ctx, storefrontProjection+
		` WHERE s.workspace_id=$1 AND s.slug=$2 AND s.enabled FOR SHARE OF s`, g.WorkspaceID, g.Slug))
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Order{}, ErrNotFound
	}
	if err != nil {
		return domain.Order{}, err
	}
	if !store.PickupLocationReady() {
		return domain.Order{}, ErrPickupAddressRequired
	}
	// Hours, closures and the merchant's pause are decided again here,
	// under the storefront lock: a pause or hours change commits either
	// before this check or after the order (#523).
	at := g.Now
	if at.IsZero() {
		at = time.Now()
	}
	sched, err := LoadPickupSchedule(ctx, tx, store, at)
	if err != nil {
		return domain.Order{}, err
	}
	// A store that schedules pickup (slot settings and hours) takes orders
	// for any open slot, now or later, unless paused; the slot is checked
	// and reserved below. Other stores must be open now.
	slots, err := PickupSlotConfigFor(ctx, tx, g.WorkspaceID)
	if err != nil {
		return domain.Order{}, err
	}
	scheduled := slots.Enabled() && len(sched.Hours) > 0
	if a := sched.At(at); !a.Open && (!scheduled || sched.Paused) {
		return domain.Order{}, &ErrPickupUnavailable{Availability: a}
	}
	if scheduled && g.SlotStart.IsZero() {
		return domain.Order{}, ErrPickupSlotRequired
	}
	if err := checkGuestOrderCaps(ctx, tx, g); err != nil {
		return domain.Order{}, err
	}
	// A returning online customer keeps one record. The email is not
	// verified, so only a customer that online checkout created (online
	// orders only, never the walk-in record) is reused, and that record is
	// never changed: what was typed goes on the order. A customer the owner
	// set up is never linked by email; the order gets its own guest record.
	// The workspace lock above stops two checkouts adding the same email.
	notes := "Online pickup — pay when the order is ready"
	var customer int
	var online bool
	err = tx.QueryRow(ctx, `
		SELECT c.id,
		       NOT c.is_walk_in
		       AND EXISTS (SELECT 1 FROM orders o WHERE o.customer_id = c.id AND o.channel = 'online_pickup')
		       AND NOT EXISTS (SELECT 1 FROM orders o WHERE o.customer_id = c.id AND o.channel <> 'online_pickup')
		FROM customers c WHERE c.workspace_id=$1 AND lower(c.email)=lower($2) ORDER BY c.id LIMIT 1`,
		g.WorkspaceID, g.Email).Scan(&customer, &online)
	switch {
	case err == nil && online:
		notes += "\nMatched to an earlier online customer by email (not verified). Entered at checkout: " + g.Name + ", " + g.Phone
	case err == nil || errors.Is(err, pgx.ErrNoRows):
		email := g.Email
		if err == nil {
			// The email belongs to a customer the owner set up. Keep it
			// off this guest record (emails are unique per store) and
			// flag it, so the owner decides whether it is the same person.
			email = ""
			notes += "\nEmail " + g.Email + " matches one of your customers, but it is not verified, so this order is not linked to them. Phone: " + g.Phone
		}
		if err := tx.QueryRow(ctx, `INSERT INTO customers (workspace_id,first_name,email,phone_number,status,price_level) VALUES ($1,$2,$3,$4,'active','retail') RETURNING id`, g.WorkspaceID, g.Name, email, g.Phone).Scan(&customer); err != nil {
			return domain.Order{}, err
		}
	default:
		return domain.Order{}, err
	}
	if g.Note != "" {
		notes += "\nCustomer note: " + g.Note
	}
	// The order is dated the store's calendar day, not the UTC one (#1313).
	o := domain.Order{WorkspaceID: g.WorkspaceID, CustomerID: customer, ClientToken: g.Token, Status: domain.OrderStatusOpen, OrderDate: config.BusinessDate(at, StoreLocation(store)), Notes: notes}
	for _, item := range g.Items {
		o.Items = append(o.Items, domain.OrderItem{ProductID: item.ProductID, Quantity: item.Quantity})
	}
	o, err = createOrderWithChannel(ctx, tx, o, g.Slug)
	if err != nil {
		return domain.Order{}, err
	}
	if domain.Cents(o.Total) != g.ExpectedCents || domain.Cents(o.Tax) != g.ExpectedTax || len(o.Items) != len(g.Items) {
		return domain.Order{}, ErrQuoteChanged
	}
	for i, item := range o.Items {
		if item.ProductID != g.Items[i].ProductID || item.Quantity != g.Items[i].Quantity || domain.Cents(item.UnitPrice) != g.UnitPrices[i] {
			return domain.Order{}, ErrQuoteChanged
		}
	}
	var slot *domain.PickupSlot
	if scheduled {
		sl, err := reservePickupSlot(ctx, tx, store, slots, o.ID, g.SlotStart, at)
		if err != nil {
			return domain.Order{}, err
		}
		slot = &sl
		o.PickupSlot = slot
		line := "Pickup time: " + PickupSlotLabel(sl) + " (store time)"
		o.Notes += "\n" + line
		if _, err := tx.Exec(ctx, `UPDATE orders SET notes = notes || $3 WHERE id = $1 AND workspace_id = $2`, o.ID, g.WorkspaceID, "\n"+line); err != nil {
			return domain.Order{}, fmt.Errorf("note pickup time: %w", err)
		}
	}
	details := store.PickupDetails()
	o.PickupDetails = &details
	if _, err := tx.Exec(ctx, `INSERT INTO pickup_workflows (order_id, checkout_email, pickup_details) VALUES ($1, $2, $3)`, o.ID, g.Email, details); err != nil {
		return domain.Order{}, fmt.Errorf("save pickup contact: %w", err)
	}
	// The store alert and the customer's confirmation commit with the
	// order and are delivered from the queue (#529).
	if _, err := EnqueuePickupMail(ctx, tx, o.ID, PickupEventStoreReceived, PickupEventReceived); err != nil {
		return domain.Order{}, err
	}
	if err := createPickupOrderTask(ctx, tx, o); err != nil {
		return domain.Order{}, err
	}
	if slot != nil {
		if _, err := tx.Exec(ctx, `UPDATE tasks SET notes = $3 || ' · ' || notes WHERE pickup_order_id = $1 AND workspace_id = $2`,
			o.ID, g.WorkspaceID, "Pickup time "+PickupSlotLabel(*slot)); err != nil {
			return domain.Order{}, fmt.Errorf("note pickup time on task: %w", err)
		}
	}
	if g.Note != "" {
		// First on the task, so whoever packs the order reads it (#1302).
		if _, err := tx.Exec(ctx, `UPDATE tasks SET notes = $3 || ' · ' || notes WHERE pickup_order_id = $1 AND workspace_id = $2`,
			o.ID, g.WorkspaceID, taskCustomerNote(g.Note)); err != nil {
			return domain.Order{}, fmt.Errorf("note customer note on task: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.Order{}, err
	}
	return o, nil
}

// checkGuestOrderCaps refuses an order over g.Caps. The caller holds the
// workspace row lock, so the store count cannot race; an advisory lock on
// the address keeps checkouts at different stores from racing past the
// email cap together.
func checkGuestOrderCaps(ctx context.Context, tx pgx.Tx, g GuestPickup) error {
	if n := g.Caps.PerStorePerHour; n > 0 {
		var placed int
		if err := tx.QueryRow(ctx, `
			SELECT count(*) FROM orders
			WHERE workspace_id = $1 AND channel = 'online_pickup' AND created_at > now() - interval '1 hour'`,
			g.WorkspaceID).Scan(&placed); err != nil {
			return fmt.Errorf("count store online orders: %w", err)
		}
		if placed >= n {
			return ErrStoreOrderLimit
		}
	}
	if n := g.Caps.PerEmailPerHour; n > 0 {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('guest-email:' || lower($1)))`, g.Email); err != nil {
			return fmt.Errorf("lock guest email: %w", err)
		}
		var placed int
		if err := tx.QueryRow(ctx, `
			SELECT count(*) FROM pickup_workflows p JOIN orders o ON o.id = p.order_id
			WHERE lower(p.checkout_email) = lower($1) AND o.created_at > now() - interval '1 hour'`,
			g.Email).Scan(&placed); err != nil {
			return fmt.Errorf("count email online orders: %w", err)
		}
		if placed >= n {
			return ErrEmailOrderLimit
		}
	}
	return nil
}
