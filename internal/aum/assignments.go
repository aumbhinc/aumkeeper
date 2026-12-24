package aum

// Assignments (#1212): the owner of a business asks one Aum Influencer they
// already know to do named work for a limited time. Nothing starts until
// that person accepts, with the confidentiality terms; accepting issues an
// ordinary access grant (grants.go) for the tools the owner named, and
// ending the assignment, by either side, revokes it in the same
// transaction. The grant stays the only thing the executor reads, so there
// is no second permission model.
//
// The person is named by the email the owner types. It is stored, not
// looked up: the business gets the same answer whether or not anyone is
// registered with it, and learns more only when that person answers.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// Assignment statuses. Expired is never stored: it is what an open
// assignment becomes at its end date.
const (
	AssignmentInvited  = "invited"
	AssignmentActive   = "active"
	AssignmentDeclined = "declined"
	AssignmentEnded    = "ended"
	AssignmentExpired  = "expired"
)

// Who ended an assignment.
const (
	EndedByOwner      = "owner"
	EndedByInfluencer = "influencer"
	EndedByWithdrawal = "withdrawal"
)

// Limits on an assignment.
const (
	MaxDeliverables = 10
	MaxTitle        = 120
	MaxScope        = 2000
	MaxNote         = 1000
	// MaxAssignmentDays counts the end date: today is 1, so an assignment
	// always fits in one grant (MaxGrant).
	MaxAssignmentDays = 30
	// MaxFinishedAssignments is how many assignments that are over a page
	// loads, newest first. Open ones always show, so they can be ended.
	MaxFinishedAssignments = 100
	// MaxInvitationsShown is how many open invitations from one business a
	// person sees, newest first, so no business can bury the others.
	MaxInvitationsShown = 5
	// MaxEntries bounds one contribution record. The influencer's entries
	// stop earlier, so they can't use up the room for the owner's answer,
	// and ending and rating always fit.
	MaxEntries         = 200
	maxDeliveryEntries = 150
)

// Errors of assignments, besides ErrDenied and ErrNotFound.
var (
	// ErrAssignment wraps what is wrong with a form, in words to show.
	ErrAssignment = errors.New("aum: invalid assignment")
	// ErrAssignmentStale: the assignment changed since the page was opened,
	// for example because the same form was sent twice. Nothing was saved.
	ErrAssignmentStale = errors.New("aum: the assignment changed since the page was opened")
	// ErrAssignmentClosed: it is not open for that any more.
	ErrAssignmentClosed = errors.New("aum: the assignment is not open for that")
)

func badAssignment(format string, a ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrAssignment}, a...)...)
}

// AssignmentProblem returns the words of an ErrAssignment, or "".
func AssignmentProblem(err error) string {
	if !errors.Is(err, ErrAssignment) {
		return ""
	}
	return strings.TrimPrefix(err.Error(), ErrAssignment.Error()+": ")
}

// Assignment is one request and everything recorded about it.
type Assignment struct {
	ID           int64
	WorkspaceID  int
	Business     string
	InvitedEmail string
	CreatedBy    int
	SpecialistID int
	Title        string
	Scope        string
	Deliverables []string
	Tools        []string
	EndsOn       time.Time // the last day, as a date
	EndsAt       time.Time // when access stops
	Status       string
	TermsVersion string
	CreatedAt    time.Time
	AcceptedAt   *time.Time
	DeclinedAt   *time.Time
	EndedAt      *time.Time
	EndedBy      string
	GrantID      int64
	Entries      []Contribution

	ledgerLen  int
	ledgerHead string
	toolRuns   int
}

// Seen is the version a form carries, so a repeated or old form saves
// nothing.
func (a Assignment) Seen() int { return a.ledgerLen }

// State is the status at now.
func (a Assignment) State(now time.Time) string {
	if (a.Status == AssignmentInvited || a.Status == AssignmentActive) && !now.Before(a.EndsAt) {
		return AssignmentExpired
	}
	return a.Status
}

// AssignmentInput is what the owner fills in.
type AssignmentInput struct {
	// Key is the form's one-time key; sending the form twice makes one
	// assignment.
	Key          string
	Email        string
	Title        string
	Scope        string
	Deliverables []string
	Tools        []string
	EndsOn       time.Time      // a date
	Location     *time.Location // the business's time zone
	Consent      bool           // the owner agrees to give the access
}

// Assignments runs assignments over the executor's registry and store.
type Assignments struct {
	Exec  *Executor
	Store *PGStore
}

// Grantable lists the tools an assignment may name.
func (s *Assignments) Grantable() []string {
	var out []string
	for _, n := range s.Exec.Tools.Names() {
		if t, ok := s.Exec.Tools.Lookup(n); ok && t.Specialists {
			out = append(out, n)
		}
	}
	return out
}

// now is stored and hashed, so it keeps only what Postgres keeps.
func (s *Assignments) now() time.Time { return s.Exec.now().UTC().Truncate(time.Microsecond) }

// manager checks in the database that actor may see the business's
// assignments: its owner or an admin. owner narrows it to the owner.
func (s *Assignments) manager(ctx context.Context, actor Actor, owner bool) (Actor, error) {
	actor, grant, err := s.Exec.member(ctx, actor, "", s.now())
	if err != nil {
		return Actor{}, err
	}
	if grant == 0 && (actor.Role == domain.RoleOwner || actor.Role == domain.RoleAdmin && !owner) {
		return actor, nil
	}
	return Actor{}, ErrDenied
}

func clean(v string) string {
	v = strings.ReplaceAll(strings.ToValidUTF8(v, ""), "\r\n", "\n")
	return strings.TrimSpace(strings.ReplaceAll(v, "\x00", ""))
}

func (s *Assignments) check(in AssignmentInput, now time.Time) (Assignment, error) {
	a := Assignment{InvitedEmail: strings.ToLower(clean(in.Email)), Title: clean(in.Title), Scope: clean(in.Scope),
		Deliverables: []string{}, Tools: []string{}, CreatedAt: now}
	if n := utf8.RuneCountInString(in.Key); n < 16 || n > 64 || clean(in.Key) != in.Key {
		return a, badAssignment("Open the page again and fill in the form.")
	}
	if n := len(a.InvitedEmail); n < 3 || n > 254 || !strings.Contains(a.InvitedEmail, "@") || strings.ContainsAny(a.InvitedEmail, " \n\t<>,;") {
		return a, badAssignment("Enter the person's email address.")
	}
	if n := utf8.RuneCountInString(a.Title); n < 1 || n > MaxTitle || strings.Contains(a.Title, "\n") {
		return a, badAssignment("Give it a title of up to %d characters.", MaxTitle)
	}
	if n := utf8.RuneCountInString(a.Scope); n < 1 || n > MaxScope {
		return a, badAssignment("Describe the work in up to %d characters.", MaxScope)
	}
	for _, d := range in.Deliverables {
		if d = clean(d); d == "" {
			continue
		}
		if utf8.RuneCountInString(d) > 160 {
			return a, badAssignment("Keep each deliverable under 160 characters.")
		}
		a.Deliverables = append(a.Deliverables, d)
	}
	if n := len(a.Deliverables); n < 1 || n > MaxDeliverables {
		return a, badAssignment("List 1 to %d deliverables, one per line.", MaxDeliverables)
	}
	if len(in.Tools) > 0 {
		tools, err := s.Exec.grantable(in.Tools)
		if err != nil {
			return a, badAssignment("Choose permissions from the list.")
		}
		a.Tools = tools
	}
	loc := in.Location
	if loc == nil {
		loc = time.UTC
	}
	y, m, d := in.EndsOn.Date()
	a.EndsOn = time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	ty, tm, td := now.In(loc).Date()
	left := a.EndsOn.Sub(time.Date(ty, tm, td, 0, 0, 0, 0, time.UTC)) / (24 * time.Hour)
	if in.EndsOn.IsZero() || left < 0 || left >= MaxAssignmentDays {
		return a, badAssignment("Choose an end date from today to %d days from now.", MaxAssignmentDays-1)
	}
	// The start of the next day, also where the clocks skip midnight.
	a.EndsAt = config.BusinessDayStart(a.EndsOn.AddDate(0, 0, 1), loc).UTC()
	// A day of 25 hours must not push it past what one grant may last.
	if limit := now.Add(MaxGrant); a.EndsAt.After(limit) {
		a.EndsAt = limit
	}
	if !in.Consent {
		return a, badAssignment("Tick the box to agree.")
	}
	return a, nil
}

// Create stores the owner's request. It looks nobody up: the answer is the
// same whether or not the email belongs to a registered Aum Influencer, and
// nothing is sent to it.
func (s *Assignments) Create(ctx context.Context, actor Actor, in AssignmentInput) error {
	actor, err := s.manager(ctx, actor, true)
	if err != nil {
		return err
	}
	a, err := s.check(in, s.now())
	if err != nil {
		return err
	}
	// The owner's own address and their own team they already know, so
	// saying no to those tells them nothing new.
	var member bool
	if err := s.Store.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM workspace_members m JOIN users u ON u.id = m.user_id
		WHERE m.workspace_id = $1 AND lower(u.email) = $2)`, actor.WorkspaceID, a.InvitedEmail).Scan(&member); err != nil {
		return err
	}
	if member {
		return badAssignment("That person is already on your team. Assignments are for people outside the business.")
	}
	_, err = s.Store.Pool.Exec(ctx, `INSERT INTO influencer_assignments
		(workspace_id, request_key, created_by, invited_email, title, scope, deliverables, tools, ends_on, ends_at, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
		ON CONFLICT (workspace_id, request_key) DO NOTHING`,
		actor.WorkspaceID, in.Key, actor.UserID, a.InvitedEmail, a.Title, a.Scope, a.Deliverables, a.Tools, a.EndsOn, a.EndsAt, a.CreatedAt)
	return err
}

// open is the condition under which an assignment is still going at $2.
const open = `(a.status IN ('invited', 'active') AND a.ends_at > $2)`

// List returns every open assignment of the business, then the newest of
// those that are over, for its owner or an admin.
func (s *Assignments) List(ctx context.Context, actor Actor) ([]Assignment, error) {
	actor, err := s.manager(ctx, actor, false)
	if err != nil {
		return nil, err
	}
	var list []Assignment
	err = s.snapshot(ctx, func(tx pgx.Tx) error {
		list, err = loadAssignments(ctx, tx, `WHERE a.workspace_id = $1 AND (`+open+` OR a.id IN (
			SELECT a.id FROM influencer_assignments a WHERE a.workspace_id = $1 AND NOT `+open+` ORDER BY a.id DESC LIMIT $3))
			ORDER BY `+open+` DESC, a.id DESC`, actor.WorkspaceID, s.now(), MaxFinishedAssignments)
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT a.id, count(DISTINCT x.id)
			FROM influencer_assignments a
			JOIN aum_access_events e ON e.grant_id = a.grant_id AND e.event = 'used'
			JOIN aum_executions x ON x.id = e.execution_id AND x.workspace_id = a.workspace_id AND x.status = 'succeeded'
			WHERE a.workspace_id = $1 GROUP BY a.id`, actor.WorkspaceID)
		if err != nil {
			return err
		}
		runs := map[int64]int{}
		var id int64
		var n int
		if _, err := pgx.ForEachRow(rows, []any{&id, &n}, func() error { runs[id] = n; return nil }); err != nil {
			return err
		}
		for i := range list {
			list[i].toolRuns = runs[list[i].ID]
		}
		return nil
	})
	return list, err
}

// End stops the assignment now and revokes its access with it. Only the
// owner may; ending twice changes nothing.
func (s *Assignments) End(ctx context.Context, actor Actor, id int64) error {
	actor, err := s.manager(ctx, actor, true)
	if err != nil {
		return err
	}
	return s.inTx(ctx, func(tx pgx.Tx) error {
		a, err := lockAssignment(ctx, tx, `a.workspace_id = $2`, id, actor.WorkspaceID)
		if err != nil {
			return err
		}
		if err := ownerLocked(ctx, tx, actor.WorkspaceID, actor.UserID); err != nil {
			return err
		}
		return a.end(ctx, tx, EndedByOwner, actor.UserID, s.now())
	})
}

// end closes an open assignment inside tx, holding its row lock, and
// revokes its grant. One that is already over is left as it is.
func (a *Assignment) end(ctx context.Context, tx pgx.Tx, by string, actorID int, now time.Time) error {
	state := a.State(now)
	if state != AssignmentInvited && state != AssignmentActive {
		return nil
	}
	if _, err := tx.Exec(ctx, `UPDATE influencer_assignments SET status = 'ended', ended_at = $3, ended_by = $4 WHERE workspace_id = $1 AND id = $2`,
		a.WorkspaceID, a.ID, now, by); err != nil {
		return err
	}
	if a.Status != AssignmentActive {
		return nil // never accepted: no access and no record to close
	}
	if a.GrantID > 0 {
		if _, err := revokeTx(ctx, tx, a.WorkspaceID, actorID, a.GrantID, now); err != nil {
			return err
		}
	}
	side := SideInfluencer
	if by == EndedByOwner {
		side = SideBusiness
	}
	return a.record(ctx, tx, Contribution{Kind: EntryEnded, Side: side, ActorID: actorID, At: now})
}

// Review confirms a delivered item, or disputes it with a reason. The owner
// or an admin may, also after the assignment ended. Nothing recorded before
// changes: a new decision is a new entry.
func (s *Assignments) Review(ctx context.Context, actor Actor, id int64, item int, confirm bool, reason string, seen int) error {
	actor, err := s.manager(ctx, actor, false)
	if err != nil {
		return err
	}
	c := Contribution{Kind: EntryConfirmed, Deliverable: item, Side: SideBusiness, ActorID: actor.UserID, At: s.now()}
	if !confirm {
		c.Kind, c.Note = EntryDisputed, clean(reason)
		if n := utf8.RuneCountInString(c.Note); n < 1 || n > MaxNote {
			return badAssignment("Say why you dispute it, in up to %d characters.", MaxNote)
		}
	}
	return s.inTx(ctx, func(tx pgx.Tx) error {
		a, err := s.lockForBusiness(ctx, tx, actor, id, seen)
		if err != nil {
			return err
		}
		if item < 1 || item > len(a.Deliverables) {
			return ErrNotFound
		}
		if state := a.Items()[item-1].State; state == "" || state == c.Kind {
			return ErrAssignmentStale
		}
		if a.ledgerLen >= MaxEntries {
			return badAssignment("This assignment's record is full (%d entries). End it and create a new one.", MaxEntries)
		}
		return a.record(ctx, tx, c)
	})
}

// Rate records the owner's satisfaction, 1 to 5, once, after the
// assignment is over.
func (s *Assignments) Rate(ctx context.Context, actor Actor, id int64, rating, seen int) error {
	actor, err := s.manager(ctx, actor, true)
	if err != nil {
		return err
	}
	if rating < 1 || rating > 5 {
		return badAssignment("Choose 1 to 5.")
	}
	return s.inTx(ctx, func(tx pgx.Tx) error {
		a, err := s.lockForBusiness(ctx, tx, actor, id, seen)
		if err != nil {
			return err
		}
		if a.Rating() != 0 || a.State(s.now()) == AssignmentActive {
			return ErrAssignmentClosed
		}
		return a.record(ctx, tx, Contribution{Kind: EntryRated, Rating: rating, Side: SideBusiness, ActorID: actor.UserID, At: s.now()})
	})
}

// lockForBusiness locks an accepted assignment of actor's business for a
// decision about the work. The person who did the work never decides, even
// if they joined the business's team since.
func (s *Assignments) lockForBusiness(ctx context.Context, tx pgx.Tx, actor Actor, id int64, seen int) (*Assignment, error) {
	a, err := lockAssignment(ctx, tx, `a.workspace_id = $2`, id, actor.WorkspaceID)
	if err != nil {
		return nil, err
	}
	if a.SpecialistID == actor.UserID {
		return nil, ErrDenied
	}
	if a.AcceptedAt == nil {
		return nil, ErrAssignmentClosed
	}
	if a.ledgerLen != seen {
		return nil, ErrAssignmentStale
	}
	return a, nil
}

// mine is the condition under which an assignment is userID's ($2): they
// answered it, or it waits for the address they have proved is theirs.
const mine = `(a.specialist_id = $2 OR (a.specialist_id IS NULL AND a.status = 'invited'
	AND a.invited_email = (SELECT lower(email) FROM users WHERE id = $2 AND email_verified_at IS NOT NULL)))`

// Mine returns the assignments of a person: open invitations and active
// work in full, everything else reduced to the title, dates, status and
// their own notes. An invitation is shown only to someone registered and
// not withdrawn, and not after it lapsed; at most MaxInvitationsShown from
// one business.
func (s *Assignments) Mine(ctx context.Context, userID int) ([]Assignment, error) {
	now := s.now()
	var list []Assignment
	err := s.snapshot(ctx, func(tx pgx.Tx) error {
		registered, err := registeredInfluencer(ctx, tx, userID, "")
		if err != nil {
			return err
		}
		list, err = loadAssignments(ctx, tx, `WHERE a.id IN (
			SELECT a.id FROM influencer_assignments a WHERE a.specialist_id = $1 AND `+open+`
			UNION ALL
			SELECT n.id FROM (SELECT a.id, row_number() OVER (PARTITION BY a.workspace_id ORDER BY a.id DESC) AS nth
				FROM influencer_assignments a WHERE a.specialist_id IS NULL AND $3 AND `+open+` AND `+strings.ReplaceAll(mine, "$2", "$1")+`) n WHERE n.nth <= $4
			UNION ALL
			(SELECT a.id FROM influencer_assignments a WHERE a.specialist_id = $1 AND NOT `+open+` ORDER BY a.id DESC LIMIT $5))
			ORDER BY `+open+` DESC, a.status, a.id DESC`, userID, now, registered, MaxInvitationsShown, MaxFinishedAssignments)
		return err
	})
	if err != nil {
		return nil, err
	}
	for i, a := range list {
		if st := a.State(now); st != AssignmentInvited && st != AssignmentActive {
			list[i] = a.over(st)
		}
	}
	return list, nil
}

// over is all the influencer keeps of an assignment that is over: nothing
// the business wrote except the title.
func (a Assignment) over(state string) Assignment {
	out := Assignment{ID: a.ID, SpecialistID: a.SpecialistID, Title: a.Title, Status: state, TermsVersion: a.TermsVersion, EndsOn: a.EndsOn,
		CreatedAt: a.CreatedAt, AcceptedAt: a.AcceptedAt, DeclinedAt: a.DeclinedAt, EndedAt: a.EndedAt}
	for _, c := range a.Entries {
		if c.Kind == EntryDelivered {
			out.Entries = append(out.Entries, Contribution{Kind: c.Kind, Deliverable: c.Deliverable, Note: c.Note, At: c.At})
		}
	}
	return out
}

// Accept starts the assignment for the person it names: they are
// registered and not withdrawn, not on the business's team, and agreed to
// the current confidentiality terms. The owner's access grant is issued in
// the same transaction, so no access exists before it. Accepting twice
// changes nothing.
func (s *Assignments) Accept(ctx context.Context, userID int, id int64, terms string, agreed bool) error {
	return s.inTx(ctx, func(tx pgx.Tx) error {
		// The registration is locked first, as withdrawing does, so a
		// withdrawal cannot slip between the check and the grant.
		if ok, err := registeredInfluencer(ctx, tx, userID, " FOR SHARE"); err != nil || !ok {
			return errors.Join(err, notFoundUnless(ok))
		}
		a, err := lockAssignment(ctx, tx, mine, id, userID)
		if err != nil {
			return err
		}
		now := s.now()
		switch a.State(now) {
		case AssignmentInvited:
		case AssignmentActive:
			return nil
		default:
			return ErrAssignmentClosed
		}
		if !agreed || terms != domain.AssignmentTermsVersion {
			return badAssignment("Read the confidentiality terms and tick the box to accept.")
		}
		var member bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM workspace_members WHERE workspace_id = $1 AND user_id = $2)`,
			a.WorkspaceID, userID).Scan(&member); err != nil {
			return err
		}
		if member || userID == a.CreatedBy {
			return badAssignment("You are on this business's team, so you can't take its assignments.")
		}
		// The consent is the owner's who created it, and only while they
		// still own the business.
		if err := ownerLocked(ctx, tx, a.WorkspaceID, a.CreatedBy); err != nil {
			if errors.Is(err, ErrDenied) {
				return ErrAssignmentClosed
			}
			return err
		}
		var grantID *int64
		if len(a.Tools) > 0 {
			g, err := s.Exec.checkGrant(a.CreatedBy, Grant{SpecialistID: userID, Tools: a.Tools, StartsAt: now, ExpiresAt: a.EndsAt,
				Consent: fmt.Sprintf("Agreed by the owner on %s for assignment %d: %s", a.CreatedAt.Format(time.DateOnly), a.ID, a.Title)}, now)
			if err != nil {
				return err
			}
			if g, err = grantTx(ctx, tx, a.WorkspaceID, a.CreatedBy, g); err != nil {
				return err
			}
			grantID = &g.ID
		}
		if _, err := tx.Exec(ctx, `UPDATE influencer_assignments SET status = 'active', specialist_id = $3, terms_version = $4,
			accepted_at = $5, grant_id = $6 WHERE workspace_id = $1 AND id = $2`, a.WorkspaceID, a.ID, userID, terms, now, grantID); err != nil {
			return err
		}
		a.TermsVersion = terms
		return a.record(ctx, tx, Contribution{Kind: EntryAccepted, Note: "Confidentiality terms " + terms, Side: SideInfluencer, ActorID: userID, At: now})
	})
}

func notFoundUnless(ok bool) error {
	if ok {
		return nil
	}
	return ErrNotFound
}

// Decline records that the person said no. Declining twice changes nothing.
func (s *Assignments) Decline(ctx context.Context, userID int, id int64) error {
	return s.inTx(ctx, func(tx pgx.Tx) error {
		if ok, err := registeredInfluencer(ctx, tx, userID, " FOR SHARE"); err != nil || !ok {
			return errors.Join(err, notFoundUnless(ok))
		}
		a, err := lockAssignment(ctx, tx, mine, id, userID)
		if err != nil {
			return err
		}
		switch a.State(s.now()) {
		case AssignmentDeclined:
			return nil
		case AssignmentInvited:
		default:
			return ErrAssignmentClosed
		}
		_, err = tx.Exec(ctx, `UPDATE influencer_assignments SET status = 'declined', specialist_id = $3, declined_at = $4
			WHERE workspace_id = $1 AND id = $2`, a.WorkspaceID, a.ID, userID, s.now())
		return err
	})
}

// Deliver records that the influencer delivered an item, with a short note.
// A disputed item may be delivered again, and a note not yet decided on may
// be corrected; both are new entries.
func (s *Assignments) Deliver(ctx context.Context, userID int, id int64, item int, note string, seen int) error {
	note = clean(note)
	return s.inTx(ctx, func(tx pgx.Tx) error {
		a, err := lockAssignment(ctx, tx, mine, id, userID)
		if err != nil {
			return err
		}
		now := s.now()
		if a.State(now) != AssignmentActive {
			return ErrAssignmentClosed
		}
		if item < 1 || item > len(a.Deliverables) {
			return ErrNotFound
		}
		if a.ledgerLen != seen {
			return ErrAssignmentStale
		}
		if a.Items()[item-1].State == EntryConfirmed {
			return ErrAssignmentClosed
		}
		if n := utf8.RuneCountInString(note); n < 1 || n > MaxNote {
			return badAssignment("Say what you delivered, in up to %d characters.", MaxNote)
		}
		if a.ledgerLen >= maxDeliveryEntries {
			return badAssignment("This assignment's record has no room for more deliveries. Ask the owner to create a new assignment.")
		}
		return a.record(ctx, tx, Contribution{Kind: EntryDelivered, Deliverable: item, Note: note, Side: SideInfluencer, ActorID: userID, At: now})
	})
}

// Leave ends the assignment from the influencer's side and gives up its
// access at once. Leaving twice changes nothing.
func (s *Assignments) Leave(ctx context.Context, userID int, id int64) error {
	return s.inTx(ctx, func(tx pgx.Tx) error {
		a, err := lockAssignment(ctx, tx, `a.specialist_id = $2`, id, userID)
		if err != nil {
			return err
		}
		return a.end(ctx, tx, EndedByInfluencer, userID, s.now())
	})
}

// EndForWithdrawal ends every active assignment of a person withdrawing
// their registration, inside that transaction. Registering again does not
// bring them back. Invitations stay as they are: the business is not told.
func (s *Assignments) EndForWithdrawal(ctx context.Context, tx pgx.Tx, userID int) error {
	rows, err := tx.Query(ctx, `SELECT id FROM influencer_assignments WHERE specialist_id = $1 AND status = 'active' ORDER BY id`, userID)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return err
	}
	for _, id := range ids {
		a, err := lockAssignment(ctx, tx, `a.specialist_id = $2`, id, userID)
		if err != nil {
			return err
		}
		if err := a.end(ctx, tx, EndedByWithdrawal, userID, s.now()); err != nil {
			return err
		}
	}
	return nil
}

func (s *Assignments) inTx(ctx context.Context, f func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, s.Store.Pool, f)
}

// snapshot runs reads that must agree with each other. An assignment and
// its entries read at different moments would look tampered with whenever
// something was recorded in between.
func (s *Assignments) snapshot(ctx context.Context, f func(pgx.Tx) error) error {
	return pgx.BeginTxFunc(ctx, s.Store.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, f)
}

type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func registeredInfluencer(ctx context.Context, q querier, userID int, lock string) (bool, error) {
	var one int
	err := q.QueryRow(ctx, `SELECT 1 FROM influencers WHERE user_id = $1 AND withdrawn_at IS NULL`+lock, userID).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// lockAssignment locks assignment id if where, with arg as $2, allows it.
// The row is locked before it is read, so what is returned is current.
func lockAssignment(ctx context.Context, tx pgx.Tx, where string, id int64, arg int) (*Assignment, error) {
	if err := tx.QueryRow(ctx, `SELECT a.id FROM influencer_assignments a WHERE a.id = $1 AND `+where+` FOR UPDATE`, id, arg).Scan(&id); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	list, err := loadAssignments(ctx, tx, `WHERE a.id = $1`, id)
	if err != nil {
		return nil, err
	}
	if len(list) != 1 {
		return nil, ErrNotFound
	}
	return &list[0], nil
}

// loadAssignments reads assignments and then their entries: q is a
// snapshot, or a transaction holding the assignment's row lock.
func loadAssignments(ctx context.Context, q querier, tail string, args ...any) ([]Assignment, error) {
	rows, err := q.Query(ctx, `SELECT a.id, a.workspace_id, w.name, a.invited_email, COALESCE(a.created_by, 0), COALESCE(a.specialist_id, 0),
		a.title, a.scope, a.deliverables, a.tools, a.ends_on, a.ends_at, a.status, a.terms_version, a.created_at, a.accepted_at,
		a.declined_at, a.ended_at, a.ended_by, COALESCE(a.grant_id, 0), a.ledger_len, a.ledger_head
		FROM influencer_assignments a JOIN workspaces w ON w.id = a.workspace_id `+tail, args...)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Assignment, error) {
		var a Assignment
		err := row.Scan(&a.ID, &a.WorkspaceID, &a.Business, &a.InvitedEmail, &a.CreatedBy, &a.SpecialistID,
			&a.Title, &a.Scope, &a.Deliverables, &a.Tools, &a.EndsOn, &a.EndsAt, &a.Status, &a.TermsVersion, &a.CreatedAt, &a.AcceptedAt,
			&a.DeclinedAt, &a.EndedAt, &a.EndedBy, &a.GrantID, &a.ledgerLen, &a.ledgerHead)
		return a, err
	})
	if err != nil || len(list) == 0 {
		return nil, err
	}
	ids := make([]int64, len(list))
	for i, a := range list {
		ids[i] = a.ID
	}
	rows, err = q.Query(ctx, `SELECT assignment_id, seq, kind, deliverable, note, rating, side, actor_id, recorded_at, prev_hash, hash
		FROM influencer_contributions WHERE assignment_id = ANY($1) ORDER BY assignment_id, seq`, ids)
	if err != nil {
		return nil, err
	}
	var id int64
	var c Contribution
	_, err = pgx.ForEachRow(rows, []any{&id, &c.Seq, &c.Kind, &c.Deliverable, &c.Note, &c.Rating, &c.Side, &c.ActorID, &c.At, &c.PrevHash, &c.Hash}, func() error {
		i := slices.Index(ids, id)
		list[i].Entries = append(list[i].Entries, c)
		return nil
	})
	return list, err
}
