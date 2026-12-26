package services

import (
	"bytes"
	"cmp"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/routines"
)

// Routine errors, shown to the person as a sentence each.
var (
	ErrRoutineMissing   = errors.New("that routine no longer exists")
	ErrRoundMissing     = errors.New("that round no longer exists")
	ErrRoundClosed      = errors.New("someone already finished that round, or the next one has started")
	ErrRoundNotYours    = errors.New("that round belongs to another role or shift")
	ErrOwnerApproves    = errors.New("only the owner can turn on a set of routines")
	ErrNothingToApprove = errors.New("there is nothing waiting for approval")
	ErrNoEventRoutine   = errors.New("nothing is set up for that yet; tell a manager")
	ErrOwnWork          = errors.New("someone else has to check work you did yourself")
	ErrReportText       = errors.New("say what happened, in up to 1,000 characters")
)

// RoutineError is a problem with what someone typed, worded for them.
type RoutineError string

func (e RoutineError) Error() string { return string(e) }

// MaxRoutines is how many routines one business can keep.
const MaxRoutines = 400

// RoutineService stages, approves and runs a business's routines (#1405).
type RoutineService struct {
	repo  *repository.RoutineRepository
	tasks *TaskService // finds the signed-in person's staff record
	loc   *time.Location
	now   func() time.Time
}

func NewRoutineService(repo *repository.RoutineRepository, tasks *TaskService, loc *time.Location) *RoutineService {
	if loc == nil {
		loc = time.UTC
	}
	return &RoutineService{repo: repo, tasks: tasks, loc: loc, now: time.Now}
}

// WithClock sets the clock, for tests.
func (s *RoutineService) WithClock(now func() time.Time) *RoutineService { s.now = now; return s }

// Now is the current time in the business's time zone.
func (s *RoutineService) Now(ctx context.Context) time.Time {
	return s.now().In(config.BusinessLocation(ctx, s.loc))
}

func manager(acct domain.Account) error {
	if acct.Workspace == nil {
		return ErrNoWorkspace
	}
	if !acct.CanManageTeam() {
		return ErrForbidden
	}
	return nil
}

// Setup is everything the Routines page shows.
type Setup struct {
	Settings routines.Settings
	Routines []domain.Routine
	// Roles nobody on the staff list holds: their rounds go to everyone on
	// shift until someone does.
	OpenRoles []string
	// PerDay is the rounds an average day will have once drafts are on.
	PerDay float64
	// Site is where the store is and what it has. Ask is what the library
	// could not settle for that place.
	Site routines.Site
	Ask  []string
	// Gaps are what a rule or safety asks for here that this business lacks
	// or has made weaker.
	Gaps []string
	// Alone is what one person alone at night cannot safely do as planned.
	Alone []string
	// CookStays is whether the owner has to confirm that a cook stays until
	// the kitchen is closed, because one person works the night and it
	// closes after the night starts. CookConfirmed is whether they did.
	CookStays, CookConfirmed bool
	// NoEmails means no owner or admin gets task emails, so nobody is
	// emailed about an emergency.
	NoEmails bool
	// DraftPrint is the fingerprint of the drafts, to approve just these.
	DraftPrint string
	// Estimated is when AumKeeper staff entered the answers about the store
	// or its times under support access (#1683), if the owner has not
	// confirmed them since. Zero otherwise.
	Estimated time.Time
	// Missing are the facts the owner must give before approving.
	Missing []error
}

// Setup loads the page for an owner or admin.
func (s *RoutineService) Setup(ctx context.Context, acct domain.Account) (Setup, error) {
	var out Setup
	if err := manager(acct); err != nil {
		return out, err
	}
	var err error
	if out.Settings, err = s.repo.Settings(ctx, acct.Workspace.ID); err != nil {
		return out, err
	}
	if out.Site, err = s.repo.Site(ctx, acct.Workspace.ID); err != nil {
		return out, err
	}
	if out.Estimated, err = s.repo.Estimated(ctx, acct.Workspace.ID); err != nil {
		return out, err
	}
	if !out.Estimated.IsZero() {
		out.Missing = append(out.Missing, ErrEstimates)
	}
	pkg, prepared, err := s.repo.Package(ctx, acct.Workspace.ID)
	if err != nil {
		return out, err
	}
	if plan, err := routines.ForSite(cmp.Or(pkg, routines.Packages[0].Key), out.Site); err == nil {
		out.Ask = plan.Ask
		// The fingerprint must be of the drafts as listed, not of an edit
		// made a moment later. Without one, nothing can be approved.
		for range 3 {
			before, err := s.repo.DraftPrint(ctx, acct.Workspace.ID, math.MaxInt32)
			if err != nil {
				return out, err
			}
			if out.Routines, err = s.repo.List(ctx, acct.Workspace.ID); err != nil {
				return out, err
			}
			after, err := s.repo.DraftPrint(ctx, acct.Workspace.ID, math.MaxInt32)
			if err != nil {
				return out, err
			}
			if before == after {
				out.DraftPrint = after
				break
			}
		}
		if pkg != "" && len(out.Site.Has) > 0 {
			out.Gaps = gaps(plan.Routines, out.Routines)
		}
	} else {
		return out, err
	}
	if pkg != "" && out.Site.Night() == "" {
		out.Missing = append(out.Missing, routines.ErrNoNight)
	}
	if pkg != "" && out.Site.Night() != "" && !sameSite(prepared, out.Site) {
		out.Missing = append(out.Missing, errors.New("prepare the set again, because your answers about the store changed"))
		out.Gaps = append([]string{"Your answers about the store changed: prepare the set again"}, out.Gaps...)
	}
	if out.Site.Night() == routines.NightOne {
		var on []routines.Template
		for _, r := range out.Routines {
			if r.Status == domain.RoutineActive || r.Status == domain.RoutineDraft && !r.StartsPaused {
				on = append(on, r.Template)
			}
		}
		if out.Alone = routines.Alone(on, out.Settings, config.BusinessLocation(ctx, s.loc)); len(out.Alone) > 0 {
			out.Missing = append(out.Missing, errors.New("change what a clerk who is alone at night cannot safely do. The list is on this page"))
		}
		until, err := s.repo.CookUntil(ctx, acct.Workspace.ID)
		if err != nil {
			return out, err
		}
		out.CookStays = routines.CookStays(out.Settings)
		out.CookConfirmed = out.CookStays && until == out.Settings.Kitchen.To
		if out.CookStays && !out.CookConfirmed {
			out.Missing = append(out.Missing, cookQuestion(out.Settings))
		}
	}
	emailed, err := s.repo.ManagersEmailed(ctx, acct.Workspace.ID)
	if err != nil {
		return out, err
	}
	out.NoEmails = emailed == 0
	titles, err := s.repo.JobTitles(ctx, acct.Workspace.ID)
	if err != nil {
		return out, err
	}
	for _, r := range out.Routines {
		c, err := routines.ParseCadence(r.Cadence)
		if err != nil {
			return out, fmt.Errorf("routine %d: %w", r.ID, err)
		}
		if r.Status == domain.RoutineActive || r.Status == domain.RoutineDraft && !r.StartsPaused {
			out.PerDay += c.PerDay(out.Settings)
			if m := c.Missing(out.Settings); m != nil && !slices.Contains(out.Missing, m) {
				out.Missing = append(out.Missing, m)
			}
		}
		if r.StaffID == 0 && !management(r.Role) && r.Role != routines.AnyoneOnShift && !held(titles, r.Role) && !slices.Contains(out.OpenRoles, r.Role) {
			out.OpenRoles = append(out.OpenRoles, r.Role)
		}
	}
	return out, nil
}

func sameSite(a, b routines.Site) bool {
	return slices.Equal(a.Jurisdictions, b.Jurisdictions) && slices.Equal(a.Has, b.Has)
}

// cookQuestion asks the owner who closes the kitchen at night.
func cookQuestion(set routines.Settings) error {
	return fmt.Errorf("confirm under Your times that a cook stays until the kitchen is closed. It closes at %02d:%02d, after the night shift starts, and a clerk who is alone never does kitchen work", set.Kitchen.To/60, set.Kitchen.To%60)
}

// newlyAlone refuses a change that would give a clerk who is alone at night
// something they cannot safely do. change edits a copy of what is running.
func (s *RoutineService) newlyAlone(ctx context.Context, acct domain.Account, cook bool, change func([]routines.Template, *routines.Settings) []routines.Template) error {
	site, err := s.repo.Site(ctx, acct.Workspace.ID)
	if err != nil || site.Night() != routines.NightOne {
		return err
	}
	set, err := s.repo.Settings(ctx, acct.Workspace.ID)
	if err != nil {
		return err
	}
	have, err := s.repo.List(ctx, acct.Workspace.ID)
	if err != nil {
		return err
	}
	var on []routines.Template
	for _, r := range have {
		if r.Status == domain.RoutineActive {
			on = append(on, r.Template)
		}
	}
	loc := config.BusinessLocation(ctx, s.loc)
	was := set
	after := change(slices.Clone(on), &set)
	for i := range on { // a new name is not a new problem
		if j := slices.IndexFunc(after, func(t routines.Template) bool { return t.Key == on[i].Key }); j >= 0 {
			on[i].Title = after[j].Title
		}
	}
	before := routines.Alone(on, was, loc)
	if len(after) == 0 {
		return nil // nothing runs yet: approval checks it
	}
	for _, x := range routines.Alone(after, set, loc) {
		if !slices.Contains(before, x) {
			return RoutineError("One person works alone at night, so this is not safe: " + x + ". Choose another time, or say that two people work at night.")
		}
	}
	if routines.CookStays(set) && !(same(was, set) && slices.ContainsFunc(on, kitchenWork)) && slices.ContainsFunc(after, kitchenWork) {
		if until, err := s.repo.CookUntil(ctx, acct.Workspace.ID); err != nil {
			return err
		} else if until != set.Kitchen.To && !cook {
			return RoutineError(sentenceOf(cookQuestion(set)))
		}
	}
	return nil
}

// kitchenWork is work that comes back in the kitchen.
func kitchenWork(t routines.Template) bool {
	return t.Department == "kitchen" && !strings.HasPrefix(t.Cadence, "on ")
}

// gaps compares what the place asks for with what the business has.
func gaps(want []routines.Template, have []domain.Routine) []string {
	var out []string
	for _, t := range want {
		if !t.Required() || t.Off {
			continue
		}
		i := slices.IndexFunc(have, func(r domain.Routine) bool { return r.Key == t.Key })
		switch {
		case i < 0:
			out = append(out, t.Title+": not in your set")
		case have[i].Status == domain.RoutinePaused:
			out = append(out, t.Title+": paused")
		default:
			if c, err := routines.ParseCadence(t.Cadence); err == nil {
				t.Cadence = c.String()
			}
			if why := routines.Loosens(t, have[i].Template); why != "" {
				out = append(out, t.Title+": yours "+why)
			}
		}
	}
	return out
}

// management roles are shown to owners and admins, wherever they are.
func management(role string) bool {
	return strings.EqualFold(role, "Manager") || strings.EqualFold(role, "Owner")
}

// holds reports whether a job title covers a role: "Night cashier" and
// "Kitchen staff" cover Cashier and Kitchen.
func holds(title, role string) bool {
	return title != "" && strings.Contains(strings.ToLower(title), strings.ToLower(role))
}

func held(titles map[int]string, role string) bool {
	for _, t := range titles {
		if holds(t, role) {
			return true
		}
	}
	return false
}

// SaveSettings keeps the shift times ("06:00, 14:00, 22:00") and kitchen
// hours ("10:00" to "22:00", both blank for no kitchen). cook is the owner
// saying that a cook stays until the kitchen is closed; see Setup.CookStays.
func (s *RoutineService) SaveSettings(ctx context.Context, acct domain.Account, shifts, open, close string, cook bool) error {
	if err := manager(acct); err != nil {
		return err
	}
	var set routines.Settings
	if strings.TrimSpace(shifts) != "" {
		starts, err := routines.ParseShiftStarts(shifts)
		if err != nil {
			return RoutineError("Shift start times: " + err.Error() + ".")
		}
		set.ShiftStarts = starts
	}
	open, close = strings.TrimSpace(open), strings.TrimSpace(close)
	if open != "" || close != "" {
		w, err := routines.ParseWindow(open + "-" + close)
		if err != nil {
			return RoutineError("Kitchen hours: give both times, like 10:00 and 22:00.")
		}
		set.Kitchen = &w
	}
	setup, err := s.Setup(ctx, acct)
	if err != nil {
		return err
	}
	owner := acct.Role == domain.RoleOwner && !acct.IsStore()
	cook = cook && routines.CookStays(set)
	if cook && !owner {
		return RoutineError("Only the owner can confirm that a cook stays until the kitchen is closed.")
	}
	confirm := func() error {
		if cook {
			return s.repo.SaveCookUntil(ctx, acct.Workspace.ID, set.Kitchen.To)
		}
		return nil
	}
	if same(set, setup.Settings) {
		if setup.CookConfirmed && owner && !cook { // they took the tick away
			if slices.ContainsFunc(setup.Routines, func(r domain.Routine) bool { return r.Status == domain.RoutineActive && kitchenWork(r.Template) }) {
				return RoutineError(sentenceOf(cookQuestion(set)))
			}
			return s.repo.SaveCookUntil(ctx, acct.Workspace.ID, -1)
		}
		return confirm() // saving again must not pass over a round about to appear
	}
	for _, r := range setup.Routines {
		c, err := routines.ParseCadence(r.Cadence)
		if err != nil {
			return err
		}
		// Shorter kitchen hours or fewer shifts mean fewer required checks.
		if r.Status == domain.RoutineActive && r.Required() && acct.Role != domain.RoleOwner && c.PerDay(set) < c.PerDay(setup.Settings)-1e-9 {
			return RoutineError("Only the owner can save these times: they mean fewer checks that a rule or people's safety asks for.")
		}
		if m := c.Missing(set); m != nil && r.Status == domain.RoutineActive {
			return RoutineError("Routines that are running need this, so it can't be empty: " + m.Error() + ". Pause them first.")
		}
	}
	if err := s.newlyAlone(ctx, acct, cook, func(on []routines.Template, now *routines.Settings) []routines.Template {
		*now = set
		return on
	}); err != nil {
		return err
	}
	if err := s.repo.SaveSettings(ctx, acct.Workspace.ID, set, s.now()); err != nil {
		return err
	}
	return confirm()
}

func same(a, b routines.Settings) bool {
	return slices.Equal(a.ShiftStarts, b.ShiftStarts) && (a.Kitchen == nil) == (b.Kitchen == nil) &&
		(a.Kitchen == nil || *a.Kitchen == *b.Kitchen)
}

// tidy makes typed text fit to store and count: browsers send line ends as
// two characters, and the database refuses a zero byte.
func tidy(s string) string {
	s = strings.ReplaceAll(strings.ToValidUTF8(s, ""), "\r\n", "\n")
	return strings.TrimSpace(strings.ReplaceAll(s, "\x00", ""))
}

// StagePackage adds a library package as drafts. Nothing runs yet.
func (s *RoutineService) StagePackage(ctx context.Context, acct domain.Account, key string) (int, error) {
	if err := manager(acct); err != nil {
		return 0, err
	}
	site, err := s.repo.Site(ctx, acct.Workspace.ID)
	if err != nil {
		return 0, err
	}
	if len(site.Has) == 0 {
		return 0, RoutineError("First say where the store is and what it has, so you get the right set.")
	}
	plan, err := routines.ForSite(key, site)
	if err != nil {
		return 0, err
	}
	refit, drop, err := s.refit(ctx, acct, site)
	if err != nil {
		return 0, err
	}
	n, err := s.stage(ctx, acct, plan.Routines)
	if err != nil {
		return n, err
	}
	for _, r := range refit {
		if err := s.repo.Update(ctx, r, s.now()); err != nil {
			return n, err
		}
	}
	for _, r := range drop {
		// Removed, not paused: its record stays, and should the old answer
		// come back, preparing makes a new draft for the owner to turn on.
		// A paused one would be forgotten.
		if err := s.repo.SetStatus(ctx, acct.Workspace.ID, r.ID, domain.RoutineRemoved, s.now()); err != nil {
			return n, err
		}
	}
	return n, s.repo.SavePackage(ctx, acct.Workspace.ID, key, site)
}

// refit finds the routines a business already has that must follow a change
// of place or night crew: those that still read as they were prepared. One
// the business has changed itself is left alone. Nothing a rule or safety
// asks for is made weaker, unless nobody is there at night any more, and only the owner may change what is running.
func (s *RoutineService) refit(ctx context.Context, acct domain.Account, now routines.Site) (change, drop []domain.Routine, err error) {
	pkg, was, err := s.repo.Package(ctx, acct.Workspace.ID)
	if err != nil || pkg == "" {
		return nil, nil, err
	}
	// Every set is looked at: a business may have prepared more than one.
	all := func(site routines.Site) (out []routines.Template, err error) {
		for _, p := range routines.Packages {
			plan, err := routines.ForSite(p.Key, site)
			if err != nil {
				return nil, err
			}
			out = append(out, plan.Routines...)
		}
		return out, nil
	}
	old, err := all(was)
	if err != nil {
		return nil, nil, err
	}
	plan, err := all(now)
	if err != nil {
		return nil, nil, err
	}
	crewSteps, crewKeys, err := routines.CrewSteps()
	if err != nil {
		return nil, nil, err
	}
	plain := func(t routines.Template) routines.Template {
		t.Steps = slices.DeleteFunc(slices.Clone(t.Steps), func(x string) bool { return crewSteps[x] })
		return t
	}
	// Closing at night takes checks out of the night, and opening again
	// puts them back.
	closed := now.Night() == routines.NightClosed || was.Night() == routines.NightClosed
	people, err := s.repo.JobTitles(ctx, acct.Workspace.ID)
	if err != nil {
		return nil, nil, err
	}
	have, err := s.repo.List(ctx, acct.Workspace.ID)
	if err != nil {
		return nil, nil, err
	}
	by := func(list []routines.Template, key string) (routines.Template, bool) {
		i := slices.IndexFunc(list, func(t routines.Template) bool { return t.Key == key })
		if i < 0 {
			return routines.Template{}, false
		}
		t := list[i]
		if c, err := routines.ParseCadence(t.Cadence); err == nil {
			t.Cadence = c.String()
		}
		t.DueMinutes = int(t.Due().Minutes())
		return t, true
	}
	same := func(a, b routines.Template) bool {
		return a.Cadence == b.Cadence && a.DueMinutes == b.DueMinutes && slices.Equal(a.Steps, b.Steps)
	}
	for _, r := range have {
		before, ok := by(old, r.Key)
		after, ok2 := by(plan, r.Key)
		if ok && ok2 && !same(r.Template, before) && slices.Equal(plain(r.Template).Steps, plain(before).Steps) {
			// The timing is the business's own. Only the words for the other
			// crew change.
			after.Cadence, after.DueMinutes = r.Cadence, r.DueMinutes
			before = r.Template
		}
		if !ok || !same(r.Template, before) || ok2 && same(before, after) {
			continue
		}
		if !ok2 {
			// The new answer has no place for it. An extra check that a rule
			// or safety asked for does no harm, so it stays.
			if r.Status == domain.RoutineDraft || r.Status == domain.RoutineActive && (now.Night() == routines.NightClosed || crewKeys[r.Key] || !r.Required()) {
				drop = append(drop, r)
			}
			continue
		}
		if r.Required() && !closed && routines.Loosens(plain(r.Template), plain(after)) != "" {
			continue
		}
		if r.Status == domain.RoutineActive && acct.Role != domain.RoleOwner {
			return nil, nil, errOwnerRefits
		}
		r.Cadence, r.DueMinutes, r.Steps = after.Cadence, after.DueMinutes, after.Steps
		if _, here := people[r.StaffID]; !here {
			r.StaffID = 0 // they left: the job's holders do it
		}
		change = append(change, r)
	}
	if acct.Role != domain.RoleOwner && slices.ContainsFunc(drop, func(r domain.Routine) bool { return r.Status == domain.RoutineActive }) {
		return nil, nil, errOwnerRefits
	}
	return change, drop, nil
}

var errOwnerRefits = RoutineError("Only the owner can prepare the set again now, because routines that are running would change.")

func (s *RoutineService) stage(ctx context.Context, acct domain.Account, list []routines.Template) (int, error) {
	have, err := s.repo.List(ctx, acct.Workspace.ID)
	if err != nil {
		return 0, err
	}
	keys := map[string]bool{}
	for _, r := range have {
		keys[r.Key] = true
	}
	total := len(have)
	list = slices.Clone(list)
	for i, t := range list {
		if err := t.Validate(); err != nil {
			return 0, err
		}
		c, err := routines.ParseCadence(t.Cadence)
		if err != nil {
			return 0, err
		}
		list[i].Cadence = c.String() // events are matched on this form
		if !keys[t.Key] {
			total++
		}
	}
	if total > MaxRoutines {
		return 0, RoutineError(fmt.Sprintf("A business can keep up to %d routines. Remove some first.", MaxRoutines))
	}
	return s.repo.Stage(ctx, acct.Workspace.ID, acct.User.ID, list)
}

// CSVColumns are the columns an import reads, in any order. Steps are
// separated by |. Proof is a list like "photo:Clean sink | temperature:Walk-in:-:41".
var CSVColumns = []string{"title", "category", "department", "role", "location", "priority", "how_often", "due_minutes", "steps", "proof", "approval"}

// ImportCSV stages the rows of a spreadsheet as drafts. A bad row stops
// the whole import, and every bad row is named.
func (s *RoutineService) ImportCSV(ctx context.Context, acct domain.Account, in io.Reader) (int, error) {
	if err := manager(acct); err != nil {
		return 0, err
	}
	data, err := io.ReadAll(in)
	if err != nil {
		return 0, err
	}
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return 0, RoutineError("That file isn't plain CSV. In Excel, choose Save as, then CSV UTF-8.")
	}
	list, err := parseRoutineCSV(bytes.NewReader(data))
	if err != nil {
		return 0, err
	}
	return s.stage(ctx, acct, list)
}

func parseRoutineCSV(in io.Reader) ([]routines.Template, error) {
	r := csv.NewReader(in)
	r.FieldsPerRecord, r.TrimLeadingSpace = -1, true
	head, err := r.Read()
	if err != nil {
		return nil, RoutineError("That file could not be read. Save the sheet as CSV with a header row.")
	}
	col := map[string]int{}
	for i, h := range head {
		h = strings.ReplaceAll(strings.ToLower(strings.TrimSpace(strings.TrimPrefix(h, "\ufeff"))), " ", "_")
		if h == "" {
			continue
		}
		if !slices.Contains(CSVColumns, h) {
			return nil, RoutineError(fmt.Sprintf("The heading %q is not one of ours. Use: %s.", h, strings.Join(CSVColumns, ", ")))
		}
		if _, twice := col[h]; twice {
			return nil, RoutineError(fmt.Sprintf("The heading %q is there twice.", h))
		}
		col[h] = i
	}
	for _, need := range []string{"title", "how_often", "steps"} {
		if _, ok := col[need]; !ok {
			return nil, RoutineError("The file needs the columns title, how_often and steps.")
		}
	}
	var out []routines.Template
	var bad []string
	seen := map[string]int{}
	for row := 2; ; row++ {
		rec, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, RoutineError(fmt.Sprintf("Row %d could not be read. Check its quotation marks.", row))
		}
		for i, c := range rec { // the mark a download puts before a cell that looks like a formula
			if len(c) > 1 && c[0] == '\'' && strings.ContainsRune("=+-@", rune(c[1])) {
				rec[i] = c[1:]
			}
		}
		if row > MaxRoutines+1 {
			return nil, RoutineError(fmt.Sprintf("Import up to %d rows at a time.", MaxRoutines))
		}
		get := func(name, def string) string {
			if i, ok := col[name]; ok && i < len(rec) {
				if v := strings.Join(strings.Fields(rec[i]), " "); v != "" {
					return v
				}
			}
			return def
		}
		if strings.TrimSpace(strings.Join(rec, "")) == "" {
			continue
		}
		t := routines.Template{
			Title: get("title", ""), Category: categoryKey(get("category", "store")), Department: strings.ToLower(get("department", "store")),
			Role: get("role", routines.AnyoneOnShift), Location: get("location", ""), Priority: strings.ToLower(get("priority", "medium")),
			Cadence: get("how_often", ""), Approval: yes(get("approval", "")),
		}
		t.Key = importKey(t.Title)
		for _, st := range strings.Split(get("steps", ""), "|") {
			if st = strings.TrimSpace(st); st != "" {
				t.Steps = append(t.Steps, st)
			}
		}
		var errs []error
		// A comma inside a cell without quotation marks moves the rest over,
		// and a lost one moves it back.
		unnamed := false
		for i, cell := range rec {
			unnamed = unnamed || strings.TrimSpace(cell) != "" && i < len(head) && strings.TrimSpace(head[i]) == ""
		}
		switch n := len(rec) - len(head); {
		case n > 0 || unnamed:
			errs = append(errs, errors.New("it has more cells than headings. Put quotation marks around a cell with a comma in it"))
		case n < 0:
			errs = append(errs, fmt.Errorf("it has %d cells and there are %d headings. Leave a cell empty, but keep its comma", len(rec), len(head)))
		}
		if a := get("approval", ""); a != "" && !yes(a) && !slices.Contains([]string{"no", "n", "false", "0"}, strings.ToLower(a)) {
			errs = append(errs, fmt.Errorf("approval should be yes or no, not %q", a))
		}
		if d := get("due_minutes", ""); d != "" {
			if t.DueMinutes, err = strconv.Atoi(d); err != nil || t.DueMinutes < 1 {
				errs = append(errs, errors.New("due_minutes must be a whole number"))
			}
		}
		if t.Proof, err = parseProof(get("proof", "")); err != nil {
			errs = append(errs, err)
		}
		if first, dup := seen[t.Key]; dup {
			errs = append(errs, fmt.Errorf("same title as row %d", first))
		}
		seen[t.Key] = row
		if err := errors.Join(append(errs, t.Validate())...); err != nil {
			bad = append(bad, fmt.Sprintf("Row %d: %s.", row, strings.ReplaceAll(err.Error(), "\n", "; ")))
		}
		out = append(out, t)
	}
	if len(bad) > 0 {
		more := ""
		if len(bad) > 10 {
			more = fmt.Sprintf(" And %d more rows.", len(bad)-10)
			bad = bad[:10]
		}
		return nil, RoutineError("Nothing was imported. " + strings.Join(bad, " ") + more)
	}
	if len(out) == 0 {
		return nil, RoutineError("The file has no rows under its header.")
	}
	return out, nil
}

func yes(s string) bool {
	return slices.Contains([]string{"yes", "y", "true", "1"}, strings.ToLower(s))
}

func categoryKey(s string) string {
	for _, c := range routines.Categories {
		if strings.EqualFold(c.Name, s) {
			return c.Key
		}
	}
	return strings.ReplaceAll(strings.ToLower(s), " ", "_")
}

// importKey keeps an imported row apart from the library and lets the same
// sheet be imported twice without doubling anything.
func importKey(title string) string {
	k := []rune("own:" + strings.ToLower(title))
	return string(k[:min(len(k), 60)])
}

// parseProof reads "kind:label" or "kind:label:lowest:highest", | between.
func parseProof(s string) ([]routines.Proof, error) {
	var out []routines.Proof
	for _, part := range strings.Split(s, "|") {
		if strings.TrimSpace(part) == "" {
			continue
		}
		f := strings.Split(part, ":")
		if len(f) != 2 && len(f) != 4 {
			return nil, fmt.Errorf("proof %q should look like photo:Clean sink or temperature:Walk-in:-:41", strings.TrimSpace(part))
		}
		p := routines.Proof{Kind: strings.ToLower(strings.TrimSpace(f[0])), Label: strings.TrimSpace(f[1])}
		if len(f) == 4 {
			for i, dst := range []**float64{&p.Min, &p.Max} {
				v := strings.TrimSpace(f[i+2])
				if v == "" || v == "-" {
					continue
				}
				n, err := strconv.ParseFloat(v, 64)
				if err != nil {
					return nil, fmt.Errorf("%q is not a number", v)
				}
				*dst = &n
			}
		}
		out = append(out, p)
	}
	return out, nil
}

// Approve turns the drafts on. Only the owner can, and only once the facts
// the drafts depend on are known. upTo is the last routine they were
// shown, so one added since waits for its own yes. seen is the fingerprint
// of what they read.
func (s *RoutineService) Approve(ctx context.Context, acct domain.Account, upTo int, seen string) (int, error) {
	if acct.Workspace == nil {
		return 0, ErrNoWorkspace
	}
	if acct.Role != domain.RoleOwner || acct.IsStore() {
		return 0, ErrOwnerApproves
	}
	setup, err := s.Setup(ctx, acct)
	if err != nil {
		return 0, err
	}
	if len(setup.Missing) > 0 {
		return 0, RoutineError("Before you turn these on: " + errors.Join(setup.Missing...).Error() + ".")
	}
	n, err := s.repo.Approve(ctx, acct.Workspace.ID, acct.User.ID, upTo, seen, s.now())
	if errors.Is(err, repository.ErrDraftsChanged) {
		return 0, RoutineError("Someone changed these routines after you opened the page. Read them again, then turn them on.")
	}
	if errors.Is(err, repository.ErrEstimatesUnconfirmed) {
		return 0, RoutineError("AumKeeper support changed the answers about your store after you opened the page. Read them at the top of this page and confirm them, then turn the routines on.")
	}
	if err == nil && n == 0 {
		err = ErrNothingToApprove
	}
	return n, err
}

// DiscardDrafts drops what is waiting for approval.
func (s *RoutineService) DiscardDrafts(ctx context.Context, acct domain.Account) error {
	if err := manager(acct); err != nil {
		return err
	}
	if acct.Role != domain.RoleOwner {
		list, err := s.repo.List(ctx, acct.Workspace.ID)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(list, func(r domain.Routine) bool { return r.Status == domain.RoutineDraft && r.Required() }) {
			return ErrOwnerDrops
		}
	}
	return s.repo.DiscardDrafts(ctx, acct.Workspace.ID)
}

// SaveSite keeps where the store is and what it has.
func (s *RoutineService) SaveSite(ctx context.Context, acct domain.Account, place, night string, has []string) error {
	if err := manager(acct); err != nil {
		return err
	}
	var site routines.Site
	places, err := routines.Places()
	if err != nil {
		return err
	}
	if place != "" {
		i := slices.IndexFunc(places, func(j routines.Jurisdiction) bool { return j.Key == place })
		if i < 0 {
			return RoutineError("Choose a place from the list.")
		}
		if w := places[i].Within; w != "" {
			site.Jurisdictions = append(site.Jurisdictions, w)
		}
		site.Jurisdictions = append(site.Jurisdictions, place)
	}
	for f := range routines.Features {
		if slices.Contains(has, f) {
			site.Has = append(site.Has, f)
		}
	}
	slices.Sort(site.Has)
	if len(site.Has) == 0 {
		return RoutineError("Tick what the store has.")
	}
	if !slices.ContainsFunc(routines.Nights, func(n struct{ Key, Name string }) bool { return n.Key == night }) {
		return RoutineError("Say who works at night. One person alone needs a different plan from two.")
	}
	site.Has = append(site.Has, night)
	return s.repo.SaveSite(ctx, acct.Workspace.ID, site)
}

// ErrRequired stops someone dropping what a rule or safety asks for by
// accident. An owner who is sure can still do it: their store, their call.
var ErrRequired = RoutineError("A rule or people's safety depends on this one. To go on anyway, tick that you are sure.")

// ErrOwnerDrops keeps such a routine from an admin.
var ErrOwnerDrops = RoutineError("Only the owner can turn off or weaken what a rule or people's safety asks for.")

// SetStatus pauses, resumes or removes one routine.
func (s *RoutineService) SetStatus(ctx context.Context, acct domain.Account, id int, status string, sure bool) error {
	if err := manager(acct); err != nil {
		return err
	}
	if !slices.Contains([]string{domain.RoutineActive, domain.RoutinePaused, domain.RoutineRemoved}, status) {
		return ErrInvalidInput
	}
	r, err := s.Routine(ctx, acct, id)
	if err != nil {
		return err
	}
	if status == domain.RoutineActive && r.Status == status {
		return nil // already on: starting again would skip a round due now
	}
	if status != domain.RoutineActive && r.Required() {
		if acct.Role != domain.RoleOwner {
			return ErrOwnerDrops
		}
		if !sure {
			return ErrRequired
		}
	}
	if status == domain.RoutineActive {
		set, err := s.repo.Settings(ctx, acct.Workspace.ID)
		if err != nil {
			return err
		}
		if c, err := routines.ParseCadence(r.Cadence); err != nil {
			return err
		} else if m := c.Missing(set); m != nil {
			return RoutineError("Before you turn this on: " + m.Error() + ".")
		}
		if err := s.newlyAlone(ctx, acct, false, func(on []routines.Template, _ *routines.Settings) []routines.Template {
			on = slices.DeleteFunc(on, func(t routines.Template) bool { return t.Key == r.Key })
			return append(on, r.Template)
		}); err != nil {
			return err
		}
	}
	return routineMissing(s.repo.SetStatus(ctx, acct.Workspace.ID, id, status, s.now()))
}

func routineMissing(err error) error {
	if errors.Is(err, repository.ErrNotFound) {
		return ErrRoutineMissing
	}
	return err
}

// Routine returns one routine for editing.
func (s *RoutineService) Routine(ctx context.Context, acct domain.Account, id int) (domain.Routine, error) {
	if err := manager(acct); err != nil {
		return domain.Routine{}, err
	}
	r, err := s.repo.Get(ctx, acct.Workspace.ID, id)
	return r, routineMissing(err)
}

// Update saves an owner's or admin's changes to one routine. Making a
// required one weaker takes an owner who is sure.
func (s *RoutineService) Update(ctx context.Context, acct domain.Account, r domain.Routine, sure bool) error {
	was, err := s.Routine(ctx, acct, r.ID)
	if err != nil {
		return err
	}
	r.WorkspaceID = acct.Workspace.ID
	c, err := routines.ParseCadence(r.Cadence)
	if err != nil {
		return RoutineError(sentenceOf(err))
	}
	r.Cadence = c.String()
	if r.DueMinutes == 0 {
		r.DueMinutes = int(c.DefaultDue().Minutes())
	}
	if err := r.Validate(); err != nil {
		return RoutineError(sentenceOf(err))
	}
	why := routines.Loosens(was.Template, r.Template)
	if why == "" && r.StaffID != 0 && r.StaffID != was.StaffID {
		why = "waits for one person"
	}
	if was.Required() && why != "" {
		if acct.Role != domain.RoleOwner {
			return ErrOwnerDrops
		}
		if !sure {
			return RoutineError("With this change it " + why + ". A rule or people's safety depends on it. To save anyway, tick that you are sure.")
		}
	}
	if r.Status == domain.RoutineActive {
		set, err := s.repo.Settings(ctx, r.WorkspaceID)
		if err != nil {
			return err
		}
		if m := c.Missing(set); m != nil {
			return RoutineError("Before you save this timing: " + m.Error() + ".")
		}
		if err := s.newlyAlone(ctx, acct, false, func(on []routines.Template, _ *routines.Settings) []routines.Template {
			on = slices.DeleteFunc(on, func(t routines.Template) bool { return t.Key == r.Key })
			return append(on, r.Template)
		}); err != nil {
			return err
		}
	}
	return routineMissing(s.repo.Update(ctx, r, s.now()))
}

func sentenceOf(err error) string {
	m := strings.ReplaceAll(err.Error(), "\n", "; ")
	r, n := utf8.DecodeRuneInString(m)
	return strings.ToUpper(string(r)) + m[n:] + "."
}

// viewer decides which open rounds a person sees and may finish.
type viewer struct {
	userID           int
	manages, onShift bool
	alone            bool // it is night, and one person works it
	staffID          int
	titles           map[int]string // active staff
	working          map[int]string // the ones clocked in
	now              time.Time
}

func (v viewer) may(r domain.Round) bool {
	switch {
	case v.manages, r.ReportedBy != 0 && r.ReportedBy == v.userID, r.ReportedByStaff != 0 && r.ReportedByStaff == v.staffID:
		return true // whoever reports a fire must see what to do
	case v.staffID == 0:
		return false
	case v.alone && r.Department == "kitchen" && r.Report == "" && !management(r.Role):
		// Nobody without a kitchen job, however late it is. Managers are
		// emailed about late critical work, wherever it is.
		return v.onShift && routines.KitchenJob(v.titles[v.staffID])
	case v.onShift && r.Priority == "critical" && r.Status == domain.RoundOpen && v.now.After(r.DueAt) && !management(r.Role) && r.Report == "":
		return true // late and critical: whoever is here must see it
	case v.active(r.StaffID):
		return r.StaffID == v.staffID
	case holds(v.titles[v.staffID], r.Role):
		return v.onShift
	case management(r.Role):
		return false
	case r.Role == routines.AnyoneOnShift || !held(v.working, r.Role):
		// Nobody here has the job, so it is everyone's: a round on the night
		// shift must not wait for someone who is at home.
		return v.onShift
	}
	return false
}

// wrote reports whether this person reported or recorded the round.
func (v viewer) wrote(r domain.Round) bool {
	is := func(user, staff int) bool { return user != 0 && user == v.userID || staff != 0 && staff == v.staffID }
	return is(r.ReportedBy, r.ReportedByStaff) || is(r.DoneByUser, r.DoneByStaff)
}

// active reports whether id is a named person who still works here.
func (v viewer) active(id int) bool { _, ok := v.titles[id]; return id != 0 && ok }

func (s *RoutineService) viewer(ctx context.Context, acct domain.Account) (viewer, error) {
	v := viewer{now: s.now(), userID: acct.User.ID, manages: acct.CanManageTeam()}
	if acct.Workspace == nil {
		return v, ErrNoWorkspace
	}
	var err error
	if v.staffID, err = s.tasks.MyStaffID(ctx, acct); err != nil || v.manages {
		return v, err
	}
	on, err := s.repo.OnShift(ctx, acct.Workspace.ID, s.now())
	if err != nil {
		return v, err
	}
	_, v.onShift = on[v.staffID] // clocked in, or planned to be here
	if v.titles, err = s.repo.JobTitles(ctx, acct.Workspace.ID); err != nil {
		return v, err
	}
	site, err := s.repo.Site(ctx, acct.Workspace.ID)
	if err != nil {
		return v, err
	}
	if site.Night() == routines.NightOne {
		set, err := s.repo.Settings(ctx, acct.Workspace.ID)
		if err != nil {
			return v, err
		}
		v.alone = routines.AtNight(set, v.now, config.BusinessLocation(ctx, s.loc))
	}
	v.working = map[int]string{}
	// Only a real clock-in means the job is covered: someone who never came
	// must not hide the work from those who did.
	for id, clocked := range on {
		if clocked {
			v.working[id] = v.titles[id]
		}
	}
	return v, nil
}

// Mine lists the open rounds this person should see now.
func (s *RoutineService) Mine(ctx context.Context, acct domain.Account) ([]domain.Round, error) {
	v, err := s.viewer(ctx, acct)
	if err != nil {
		return nil, err
	}
	all, err := s.repo.Open(ctx, acct.Workspace.ID)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(all, func(r domain.Round) bool { return !v.may(r) }), nil
}

// Waiting lists rounds an owner or admin has to check.
func (s *RoutineService) Waiting(ctx context.Context, acct domain.Account) ([]domain.Round, error) {
	if err := manager(acct); err != nil {
		return nil, err
	}
	return s.repo.Waiting(ctx, acct.Workspace.ID)
}

// Round returns one round to someone who may see it.
func (s *RoutineService) Round(ctx context.Context, acct domain.Account, id int) (domain.Round, error) {
	v, err := s.viewer(ctx, acct)
	if err != nil {
		return domain.Round{}, err
	}
	r, err := s.repo.Round(ctx, acct.Workspace.ID, id)
	if errors.Is(err, repository.ErrNotFound) {
		return r, ErrRoundMissing
	}
	if err != nil {
		return r, err
	}
	if !v.may(r) && (r.DoneByStaff == 0 || r.DoneByStaff != v.staffID) {
		return domain.Round{}, ErrRoundNotYours
	}
	// What somebody reported can be about a person's health or a crime. Once
	// it is dealt with, only they, whoever recorded it and managers read it.
	if r.Report != "" && r.Status != domain.RoundOpen && !v.manages && !v.wrote(r) {
		return domain.Round{}, ErrRoundNotYours
	}
	return r, nil
}

// Photo returns a round's photo to someone who may see the round.
func (s *RoutineService) Photo(ctx context.Context, acct domain.Account, id int) (string, []byte, time.Time, error) {
	if _, err := s.Round(ctx, acct, id); err != nil {
		return "", nil, time.Time{}, err
	}
	ct, data, at, err := s.repo.Photo(ctx, acct.Workspace.ID, id)
	if errors.Is(err, repository.ErrNotFound) {
		err = ErrRoundMissing
	}
	return ct, data, at, err
}

// RoundInput is what a person typed on a round. Values line up with the
// round's proof; a photo's value is ignored.
type RoundInput struct {
	Values []string
	// Why, for each proof, says it was not possible: nothing cooked yet, the
	// power is still off. It replaces the value and is flagged.
	Why   []string
	Photo []byte
	Note  string
	// Broken, if set, says what needs repair and opens a repair task.
	Broken string
	// SameAs is the open repair this is about, or 0 for a new problem.
	SameAs int
}

// Finish records a round. Every piece of proof is required: without it the
// round stays open. A reading outside its limits is saved and flagged.
func (s *RoutineService) Finish(ctx context.Context, acct domain.Account, id int, in RoundInput) (domain.Round, error) {
	r, err := s.Round(ctx, acct, id)
	if err != nil {
		return r, err
	}
	f := repository.Finish{At: s.now(), UserID: acct.User.ID, Name: actorName(acct), Note: tidy(in.Note)}
	if f.StaffID, err = s.tasks.MyStaffID(ctx, acct); err != nil {
		return r, err
	}
	in.Broken = strings.Join(strings.Fields(tidy(in.Broken)), " ")
	if utf8.RuneCountInString(f.Note) > 1000 || utf8.RuneCountInString(in.Broken) > 1000 {
		return r, RoutineError("Keep each note under 1,000 characters.")
	}
	for i, p := range r.Proof {
		v := ""
		if i < len(in.Values) {
			v = tidy(in.Values[i])
		}
		rd := domain.Reading{Label: p.Label, Kind: p.Kind}
		if i < len(in.Why) && tidy(in.Why[i]) != "" && p.Kind != routines.ProofNote {
			if v != "" || p.Kind == routines.ProofPhoto && len(in.Photo) > 0 {
				return r, RoutineError("Give the reading or say why it was not possible, not both: " + p.Label + ".")
			}
			if rd.Why = tidy(in.Why[i]); utf8.RuneCountInString(rd.Why) > 300 {
				return r, RoutineError("Keep the reason under 300 characters.")
			}
			rd.Out, f.OutOfRange = true, true
			f.Readings = append(f.Readings, rd)
			continue
		}
		switch p.Kind {
		case routines.ProofPhoto:
			if len(in.Photo) == 0 {
				if r.HasPhoto { // sent back: the earlier photo still counts
					continue
				}
				return r, RoutineError("Add a photo, or say why it is not possible: " + p.Label + ".")
			}
			m, err := CheckUpload(in.Photo)
			var me *MediaError
			if errors.As(err, &me) {
				return r, RoutineError(me.Msg)
			}
			if err != nil {
				return r, err
			}
			if m.Kind != domain.MediaPhoto {
				return r, RoutineError("Add a photo, not a video: " + p.Label + ".")
			}
			f.Photo, f.PhotoType = m.Data, m.ContentType
			continue
		case routines.ProofNote:
			if v == "" || utf8.RuneCountInString(v) > 1000 {
				return r, RoutineError("Write a note: " + p.Label + ".")
			}
			rd.Text = v
		default:
			n, err := strconv.ParseFloat(strings.ReplaceAll(strings.TrimPrefix(v, "$"), ",", ""), 64)
			if err != nil || math.IsNaN(n) || math.Abs(n) > 1e9 {
				return r, RoutineError("Enter a number, or say why it is not possible: " + p.Label + ".")
			}
			rd.Value, rd.Out = &n, p.OutOfRange(n)
			f.OutOfRange = f.OutOfRange || rd.Out
		}
		f.Readings = append(f.Readings, rd)
	}
	if in.Broken != "" {
		f.Repair, f.SameAs = repairTask(in.Broken, r.Title+" at "+where(r), r.Priority, r.OccursAt.In(config.BusinessLocation(ctx, s.loc))), in.SameAs
	}
	switch err := s.repo.Done(ctx, acct.Workspace.ID, id, f); {
	case errors.Is(err, repository.ErrAlreadyDone):
		return r, ErrRoundClosed
	case errors.Is(err, repository.ErrNotFound):
		return r, ErrRoundMissing
	case err != nil:
		return r, err
	}
	return s.repo.Round(ctx, acct.Workspace.ID, id)
}

func where(r domain.Round) string {
	if r.Location == "" {
		return "the business"
	}
	return r.Location
}

// repairTask names the task after the problem, so two are told apart.
func repairTask(what, found, priority string, at time.Time) *domain.Task {
	title := []rune("Repair: " + strings.Join(strings.Fields(what), " "))
	if len(title) > 120 {
		title = append(title[:119], '…')
	}
	return &domain.Task{Title: string(title), Priority: priority, Notes: what + "\n\n" + found + ", " + at.Format("Jan 2, 3:04 PM") + "."}
}

// OpenRepairs lists unfinished repairs this round could be about.
func (s *RoutineService) OpenRepairs(ctx context.Context, r domain.Round) ([]domain.Task, error) {
	return s.repo.OpenRepairs(ctx, r.WorkspaceID, r.RoutineID)
}

// CanRecord reports whether a round still accepts a result.
func (s *RoutineService) CanRecord(r domain.Round) bool {
	return r.Status == domain.RoundOpen || r.Status == domain.RoundMissed && r.DueAt.After(s.now().Add(-time.Hour))
}

// Emergencies can be reported with one tap and no typing. Managers are
// emailed about all of routines.Emergencies, which has these and more.
var Emergencies = []string{"fire", "gas_smell", "medical", "incident", "fuel_spill", "hazard", "severe_weather"}

// Report starts the routines for something that just happened. A broken
// piece of equipment also opens its repair at once, so it waits for nobody.
// joined says that this only repeated a report they made minutes ago.
// fresh says that they mean another one, so it never joins an earlier report.
func (s *RoutineService) Report(ctx context.Context, acct domain.Account, event, what, token string, fresh bool) (id int, joined bool, err error) {
	if acct.Workspace == nil {
		return 0, false, ErrNoWorkspace
	}
	what = tidy(what)
	if what == "" && slices.Contains(Emergencies, event) {
		what = repository.OneTap // steps first, typing later
	}
	if what == "" || utf8.RuneCountInString(what) > 1000 {
		return 0, false, ErrReportText
	}
	if !slices.Contains(routines.Events, event) || len(token) < 16 || len(token) > 64 {
		return 0, false, ErrInvalidInput
	}
	var fix *repository.Finish
	if event == "equipment_failure" {
		now := s.now()
		fix = &repository.Finish{Repair: repairTask(what, "Reported by "+actorName(acct), "critical", now.In(config.BusinessLocation(ctx, s.loc))),
			UserID: acct.User.ID, Name: actorName(acct)}
	}
	staffID, err := s.tasks.MyStaffID(ctx, acct)
	if err != nil {
		return 0, false, err
	}
	ids, joined, err := s.repo.Report(ctx, acct.Workspace.ID, acct.User.ID, staffID, event, what, token, fresh, s.now(), fix)
	switch {
	case errors.Is(err, repository.ErrNotFound):
		return 0, false, ErrNoEventRoutine
	case err != nil:
		return 0, false, err
	}
	return ids[0], joined, nil
}

// Check approves a submitted round, or sends it back saying what to fix.
func (s *RoutineService) Check(ctx context.Context, acct domain.Account, id int, ok bool, note string) error {
	if err := manager(acct); err != nil {
		return err
	}
	note = tidy(note)
	if !ok && note == "" || utf8.RuneCountInString(note) > 500 {
		return RoutineError("Say what needs fixing, in up to 500 characters.")
	}
	r, err := s.repo.Round(ctx, acct.Workspace.ID, id)
	if errors.Is(err, repository.ErrNotFound) {
		return ErrRoundMissing
	}
	if err != nil {
		return err
	}
	// An owner may be the only manager; an admin has an owner above them.
	if ok && acct.Role != domain.RoleOwner && r.DoneByUser == acct.User.ID {
		return ErrOwnWork
	}
	err = s.repo.Check(ctx, acct.Workspace.ID, id, ok, note, actorName(acct), s.now())
	if errors.Is(err, repository.ErrNotFound) {
		return ErrRoundMissing
	}
	return err
}

// RoutineRanges are the periods a report covers.
var RoutineRanges = []string{"shift", "day", "week", "month"}

// RoutineReport is one period: a shift handover or an owner's summary.
type RoutineReport struct {
	Range    string
	From, To time.Time
	// Every round that came due falls in exactly one of these.
	Done, Late, Waiting, Missed, Open int
	Attention                         []domain.Round // out of range, critical and missed, or with a repair
	StillOpen                         []domain.Round // carried into the next shift, from any time
	People                            []domain.RoundPerson
}

// Total is how many rounds came due.
func (r RoutineReport) Total() int { return r.Done + r.Late + r.Waiting + r.Missed + r.Open }

// Summary reports the current shift, or the last day, week or month up to
// now, in business time.
func (s *RoutineService) Summary(ctx context.Context, acct domain.Account, rng string) (RoutineReport, error) {
	rep := RoutineReport{Range: rng}
	if err := manager(acct); err != nil {
		return rep, err
	}
	loc := config.BusinessLocation(ctx, s.loc)
	now := s.now()
	rep.To = now
	switch rng {
	case "week":
		rep.From = config.BusinessDayStart(config.BusinessDate(now, loc).AddDate(0, 0, -6), loc)
	case "month":
		rep.From = config.BusinessDayStart(config.BusinessDate(now, loc).AddDate(0, -1, 1), loc)
	case "day":
		rep.From = now.Add(-24 * time.Hour)
	default:
		rep.Range, rep.From = "shift", now.Add(-8*time.Hour)
		set, err := s.repo.Settings(ctx, acct.Workspace.ID)
		if err != nil {
			return rep, err
		}
		if t, ok := (routines.Cadence{Unit: routines.ShiftStart, Every: 1}).Latest(now.AddDate(0, 0, -2), now, loc, set); ok {
			rep.From = t
		}
	}
	list, err := s.repo.Between(ctx, acct.Workspace.ID, rep.From, now.Add(time.Second))
	if err != nil {
		return rep, err
	}
	hours, err := s.repo.HoursBetween(ctx, acct.Workspace.ID, rep.From, now)
	if err != nil {
		return rep, err
	}
	type who struct {
		staff int
		name  string
	}
	people := map[who]*domain.RoundPerson{}
	for _, r := range list {
		switch {
		case r.Status == domain.RoundMissed:
			rep.Missed++
		case r.Status == domain.RoundOpen:
			rep.Open++
		case r.Status == domain.RoundSubmitted:
			rep.Waiting++
		case r.Late(now):
			rep.Late++
		default:
			rep.Done++
		}
		if r.OutOfRange || r.TaskID != 0 || r.Status == domain.RoundMissed && r.Priority == "critical" {
			rep.Attention = append(rep.Attention, r)
		}
		if r.DoneAt == nil {
			continue
		}
		k := who{r.DoneByStaff, ""}
		if r.DoneByStaff == 0 {
			k.name = r.DoneByName
		}
		if people[k] == nil {
			people[k] = &domain.RoundPerson{Name: r.DoneByName, Hours: hours[r.DoneByStaff]}
		}
		people[k].Done++
		if r.Late(now) {
			people[k].Late++
		}
	}
	for _, p := range people {
		rep.People = append(rep.People, *p)
	}
	slices.SortFunc(rep.People, func(a, b domain.RoundPerson) int { return strings.Compare(a.Name, b.Name) })
	rep.StillOpen, err = s.repo.Open(ctx, acct.Workspace.ID)
	return rep, err
}

// Events lists what this business has a running routine for.
func (s *RoutineService) Events(ctx context.Context, acct domain.Account) ([]string, error) {
	if acct.Workspace == nil {
		return nil, ErrNoWorkspace
	}
	have, err := s.repo.Events(ctx, acct.Workspace.ID)
	if err != nil {
		return nil, err
	}
	// Emergencies first, as routines.Events lists them.
	var out []string
	for _, e := range routines.Events {
		if slices.Contains(have, e) {
			out = append(out, e)
		}
	}
	return out, nil
}

// PlanWorkload estimates each shift's work for a crew, and suggests quieter
// times for what does not fit. It uses what runs and what is staged. cut
// says time ran out before every suggestion was tried.
func (s *RoutineService) PlanWorkload(ctx context.Context, acct domain.Account, crews []routines.Crew, free float64) (loads []routines.ShiftLoad, moves []routines.Move, cut bool, err error) {
	setup, err := s.Setup(ctx, acct)
	if err != nil {
		return nil, nil, false, err
	}
	setup.Missing = slices.DeleteFunc(setup.Missing, func(error) bool { return len(setup.Alone) > 0 }) // planning is how to find out
	if len(setup.Missing) > 0 {
		return nil, nil, false, RoutineError("Before planning: " + errors.Join(setup.Missing...).Error() + ".")
	}
	var list []routines.Template
	for _, r := range setup.Routines {
		if r.Status == domain.RoutineActive || r.Status == domain.RoutineDraft && !r.StartsPaused {
			list = append(list, r.Template)
		}
	}
	loc, as := config.BusinessLocation(ctx, s.loc), routines.Assumptions{FreeShare: free}
	// One plan must not tie up a machine: suggestions stop when time is up.
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	loads, err = routines.Workload(ctx, list, setup.Settings, crews, s.Now(ctx), 28, loc, as)
	if errors.Is(err, routines.ErrNoShifts) {
		return nil, nil, false, RoutineError("Before planning: " + err.Error() + ".")
	}
	if ctx.Err() != nil {
		return nil, nil, true, RoutineError("There are too many routines to plan at once.")
	}
	if err != nil {
		return nil, nil, false, err
	}
	_, moves, err = routines.Suggest(ctx, list, setup.Settings, crews, s.Now(ctx), loc, as)
	return loads, moves, ctx.Err() != nil, err
}
