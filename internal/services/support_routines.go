package services

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/routines"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Estimated answers (#1683). AumKeeper staff can enter a store's answers
// and times for its owner under support access. They are estimates: the
// owner reads them and confirms, and until then nothing can be turned on.

// ErrEstimates is what an owner still has to do while estimates wait.
var ErrEstimates = errors.New("check the answers AumKeeper support estimated for you, at the top of this page, and confirm them")

// EstimatePrint is a fingerprint of the answers an owner is asked to
// confirm, so they confirm only what they read.
func (s Setup) EstimatePrint() string {
	h := sha256.New()
	fmt.Fprintln(h, s.Estimated.UTC().Format(time.RFC3339Nano), s.Settings.ShiftStarts, s.Site.Jurisdictions, s.Site.Has)
	if k := s.Settings.Kitchen; k != nil {
		fmt.Fprintln(h, k.From, k.To)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// ConfirmEstimates records that the owner read the answers AumKeeper staff
// estimated and that they are right. seen is the EstimatePrint of the page
// they read. Only the owner can: these are facts about their own store.
func (s *RoutineService) ConfirmEstimates(ctx context.Context, acct domain.Account, seen string) error {
	if err := manager(acct); err != nil {
		return err
	}
	if acct.Role != domain.RoleOwner || acct.IsStore() {
		return RoutineError("Only the owner can confirm these answers.")
	}
	setup, err := s.Setup(ctx, acct)
	if err != nil {
		return err
	}
	if setup.Estimated.IsZero() {
		return nil // already confirmed, perhaps from another tab
	}
	changed := RoutineError("These answers changed after you opened the page. Read them again, then confirm.")
	if seen != setup.EstimatePrint() {
		return changed
	}
	ok, err := s.repo.ConfirmEstimates(ctx, acct.Workspace.ID, setup.Estimated, acct.User.Email)
	if err == nil && !ok {
		return changed
	}
	return err
}

// OnTx returns the service working inside tx: what it reads and saves is
// part of that transaction and is kept only if the caller commits it.
func (s *RoutineService) OnTx(tx pgx.Tx) *RoutineService {
	c := *s
	c.repo = s.repo.OnTx(tx)
	return &c
}

// SupportRoutines is what AumKeeper staff may do with a store's routines
// under owner-granted support access (#1683): say where the store is and
// who works at night, enter its times, and prepare a set. All of it is a
// draft or an estimate. There is no way from here to turn a routine on, to
// change or remove one, or to confirm anything for the owner, and nothing
// is saved while the business has a routine that is on or paused.
type SupportRoutines struct {
	Pool     *pgxpool.Pool
	Routines *RoutineService
}

// account is how the routines service sees staff: with what an admin of
// the business may do, never an owner, and as nobody on its team.
func (s SupportRoutines) account(ctx context.Context, w repository.SupportWorkspace) (context.Context, domain.Account) {
	acct := domain.Account{Workspace: &domain.Workspace{ID: w.ID, Name: w.Name, TimeZone: w.TimeZone}, Role: domain.RoleAdmin}
	return config.WithBusinessLocation(ctx, w.TimeZone), acct
}

// SupportRoutinesPage is what the staff page shows.
type SupportRoutinesPage struct {
	Workspace repository.SupportWorkspace
	Setup     Setup
	// Started means a routine is on or paused here, so staff can change nothing.
	Started bool
}

// Page loads the setup of business ws for staff. ErrNotProspect unless the
// business is unclaimed or its owner's grant includes routines.
func (s SupportRoutines) Page(ctx context.Context, ws int) (SupportRoutinesPage, error) {
	var out SupportRoutinesPage
	w, err := repository.SupportRoutinesWorkspace(ctx, s.Pool, ws)
	if err != nil {
		return out, err
	}
	out.Workspace = w
	if out.Started, err = repository.SupportRoutinesStarted(ctx, s.Pool, ws); err != nil {
		return out, err
	}
	ctx, acct := s.account(ctx, w)
	out.Setup, err = s.Routines.Setup(ctx, acct)
	return out, err
}

// storeWords and timesWords put answers in the record as people read them.
func storeWords(site routines.Site) map[string]any {
	place, night := "", site.Night()
	if n := len(site.Jurisdictions); n > 0 {
		place = site.Jurisdictions[n-1]
	}
	has := slices.DeleteFunc(slices.Clone(site.Has), func(f string) bool { return f == night })
	slices.Sort(has)
	return map[string]any{"place": place, "night": night, "has": strings.Join(has, " ")}
}

func timesWords(set routines.Settings) map[string]any {
	clock := func(m int) string { return fmt.Sprintf("%02d:%02d", m/60, m%60) }
	var shifts []string
	for _, m := range set.ShiftStarts {
		shifts = append(shifts, clock(m))
	}
	kitchen := ""
	if k := set.Kitchen; k != nil {
		kitchen = clock(k.From) + "-" + clock(k.To)
	}
	return map[string]any{"shifts": strings.Join(shifts, " "), "kitchen": kitchen}
}

// SaveStore keeps where the store is, what it has and who works at night,
// as an estimate for the owner to confirm. The record keeps the answers
// that were there before, so they can be put back.
func (s SupportRoutines) SaveStore(ctx context.Context, admin string, ws int, place, night string, has []string) error {
	return repository.WithSupportRoutines(ctx, s.Pool, admin, ws, "routines_store_estimated", true, func(tx pgx.Tx, w repository.SupportWorkspace) (map[string]any, error) {
		ctx, acct := s.account(ctx, w)
		svc := s.Routines.OnTx(tx)
		was, err := svc.repo.Site(ctx, ws)
		if err != nil {
			return nil, err
		}
		if err := svc.SaveSite(ctx, acct, place, night, has); err != nil {
			return nil, err
		}
		now, err := svc.repo.Site(ctx, ws)
		detail := storeWords(now)
		detail["was"] = storeWords(was)
		return detail, err
	})
}

// SaveTimes keeps the shift start times and kitchen hours, as an estimate
// for the owner to confirm. Staff never confirm that a cook stays.
func (s SupportRoutines) SaveTimes(ctx context.Context, admin string, ws int, shifts, open, close string) error {
	return repository.WithSupportRoutines(ctx, s.Pool, admin, ws, "routines_times_estimated", true, func(tx pgx.Tx, w repository.SupportWorkspace) (map[string]any, error) {
		ctx, acct := s.account(ctx, w)
		svc := s.Routines.OnTx(tx)
		was, err := svc.repo.Settings(ctx, ws)
		if err != nil {
			return nil, err
		}
		if err := svc.SaveSettings(ctx, acct, shifts, open, close, false); err != nil {
			return nil, err
		}
		now, err := svc.repo.Settings(ctx, ws)
		detail := timesWords(now)
		detail["was"] = timesWords(was)
		return detail, err
	})
}

// Prepare stages a library set as drafts and says how many were new. It is
// several saves, kept together or not at all.
func (s SupportRoutines) Prepare(ctx context.Context, admin string, ws int, key string) (int, error) {
	added := 0
	err := repository.WithSupportRoutines(ctx, s.Pool, admin, ws, "routines_prepared", false, func(tx pgx.Tx, w repository.SupportWorkspace) (map[string]any, error) {
		ctx, acct := s.account(ctx, w)
		svc := s.Routines.OnTx(tx)
		before, err := svc.repo.List(ctx, ws)
		if err != nil {
			return nil, err
		}
		n, err := svc.StagePackage(ctx, acct, key)
		if err != nil {
			return nil, err
		}
		after, err := svc.repo.List(ctx, ws)
		added = n
		return map[string]any{"set": key, "added": n, "drafts_before": len(before), "drafts_after": len(after)}, err
	})
	if err != nil {
		added = 0
	}
	return added, err
}
