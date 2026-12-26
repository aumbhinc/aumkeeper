package aum

// The contribution record of one assignment (#1213): what was accepted,
// delivered, confirmed, disputed and rated, as rows that are only added.
// The database refuses to change or remove one
// (preserve_influencer_contribution), and each row's hash covers the row
// and the hash before it, starting from the agreed terms, so a change made
// around the application is noticed. It is evidence of tampering, not
// proof against someone who controls the whole database and recomputes
// every hash. There is no score and no money here.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Kinds of contribution entries.
const (
	EntryAccepted  = "accepted"
	EntryDelivered = "delivered"
	EntryConfirmed = "confirmed"
	EntryDisputed  = "disputed"
	EntryEnded     = "ended"
	EntryRated     = "rated"
)

// Who made an entry.
const (
	SideBusiness   = "business"
	SideInfluencer = "influencer"
)

// Contribution is one entry.
type Contribution struct {
	Seq         int
	Kind        string
	Deliverable int // 1-based; 0 for entries about the whole assignment
	Note        string
	Rating      int
	Side        string
	ActorID     int
	At          time.Time
	PrevHash    string
	Hash        string
}

// ErrTampered: the stored record does not match its own hashes.
var ErrTampered = errors.New("aum: the contribution record was changed")

func hashJSON(v ...any) string {
	b, err := json.Marshal(v)
	if err != nil { // strings, numbers and slices of strings always encode
		panic(err)
	}
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// agreedHash is where the chain starts: what both sides agreed to.
func (a Assignment) agreedHash() string {
	return hashJSON(a.ID, a.WorkspaceID, a.Title, a.Scope, a.Deliverables, a.Tools, a.EndsAt.UnixMicro(), a.TermsVersion)
}

func (a Assignment) entryHash(c Contribution) string {
	return hashJSON(a.ID, a.WorkspaceID, c.PrevHash, c.Seq, c.Kind, c.Deliverable, c.Note, c.Rating, c.Side, c.ActorID, c.At.UnixMicro())
}

// VerifyLedger checks a's entries against the agreed terms, their own
// hashes and the length and last hash kept on the assignment, and that the
// person and time of acceptance on the assignment are those recorded. A
// SpecialistID of 0 means the account was removed; the record keeps its ID.
// Status, who created it, the invited email and the end are not covered.
func VerifyLedger(a Assignment) error {
	prev := a.agreedHash()
	if len(a.Entries) > 0 {
		c := a.Entries[0]
		if c.Kind != EntryAccepted || a.AcceptedAt == nil || !a.AcceptedAt.Equal(c.At) || (a.SpecialistID != 0 && a.SpecialistID != c.ActorID) {
			return fmt.Errorf("%w: assignment %d was accepted by someone else or at another time", ErrTampered, a.ID)
		}
	}
	for i, c := range a.Entries {
		if c.Seq != i+1 || c.PrevHash != prev || c.Hash != a.entryHash(c) {
			return fmt.Errorf("%w: assignment %d, entry %d", ErrTampered, a.ID, i+1)
		}
		prev = c.Hash
	}
	if len(a.Entries) != a.ledgerLen || (len(a.Entries) > 0 && prev != a.ledgerHead) {
		return fmt.Errorf("%w: assignment %d has %d entries of %d", ErrTampered, a.ID, len(a.Entries), a.ledgerLen)
	}
	return nil
}

// record adds c to a's ledger inside tx. The caller holds the assignment's
// row lock.
func (a *Assignment) record(ctx context.Context, tx pgx.Tx, c Contribution) error {
	c.Seq, c.PrevHash = a.ledgerLen+1, a.ledgerHead
	if a.ledgerLen == 0 {
		c.PrevHash = a.agreedHash()
	}
	c.Hash = a.entryHash(c)
	if _, err := tx.Exec(ctx, `INSERT INTO influencer_contributions
		(workspace_id, assignment_id, seq, kind, deliverable, note, rating, side, actor_id, recorded_at, prev_hash, hash)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)`,
		a.WorkspaceID, a.ID, c.Seq, c.Kind, c.Deliverable, c.Note, c.Rating, c.Side, c.ActorID, c.At, c.PrevHash, c.Hash); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE influencer_assignments SET ledger_len = $3, ledger_head = $4 WHERE workspace_id = $1 AND id = $2`,
		a.WorkspaceID, a.ID, c.Seq, c.Hash); err != nil {
		return err
	}
	a.ledgerLen, a.ledgerHead = c.Seq, c.Hash
	a.Entries = append(a.Entries, c)
	return nil
}

// Deliverable is one agreed item and how it stands.
type Deliverable struct {
	No    int
	Title string
	// State is "" until delivered, then the kind of its latest entry.
	State string
	// Note is the latest delivery note; Reason the latest dispute's.
	Note, Reason string
	DeliveredAt  *time.Time
	// Disputed is true once it was ever disputed, whatever came later.
	Disputed bool
}

// Items returns the deliverables with their state from the ledger.
func (a Assignment) Items() []Deliverable {
	out := make([]Deliverable, len(a.Deliverables))
	for i, t := range a.Deliverables {
		out[i] = Deliverable{No: i + 1, Title: t}
	}
	for _, c := range a.Entries {
		if c.Deliverable < 1 || c.Deliverable > len(out) {
			continue
		}
		d := &out[c.Deliverable-1]
		d.State = c.Kind
		switch c.Kind {
		case EntryDelivered:
			at := c.At
			d.Note, d.DeliveredAt = c.Note, &at
		case EntryDisputed:
			d.Reason, d.Disputed = c.Note, true
		}
	}
	return out
}

// Facts are counts taken from the record, never typed in or scored.
type Facts struct {
	Agreed    int
	Delivered int
	Confirmed int // confirmed and not disputed since
	Disputed  int // ever disputed, also when confirmed later
	// DaysToDeliver is whole days from acceptance until every deliverable
	// had been delivered once; nil until then.
	DaysToDeliver *int
	// ToolRuns are the Aum tool runs that succeeded under this
	// assignment's grant.
	ToolRuns int
}

// Facts measures the assignment.
func (a Assignment) Facts() Facts {
	f := Facts{Agreed: len(a.Deliverables), ToolRuns: a.toolRuns}
	first := map[int]bool{}
	var last time.Time
	for _, c := range a.Entries {
		if c.Kind == EntryDelivered && !first[c.Deliverable] {
			first[c.Deliverable] = true
			last = c.At
		}
	}
	f.Delivered = len(first)
	for _, d := range a.Items() {
		if d.State == EntryConfirmed {
			f.Confirmed++
		}
		if d.Disputed {
			f.Disputed++
		}
	}
	if f.Delivered == f.Agreed && a.AcceptedAt != nil {
		days := int(last.Sub(*a.AcceptedAt) / (24 * time.Hour))
		f.DaysToDeliver = &days
	}
	return f
}

// Rating is the owner's satisfaction, 1 to 5, or 0 when not rated.
func (a Assignment) Rating() int {
	for _, c := range a.Entries {
		if c.Kind == EntryRated {
			return c.Rating
		}
	}
	return 0
}
