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
	ok, err := s.repo.ConfirmEstimates(ctx, acct.Workspace.ID, setup.Estimated)
	if err == nil && !ok {
		return changed
	}
	return err
}

// SupportRoutines is what AumKeeper staff may do with a store's routines
// under owner-granted support access (#1683): say where the store is and
// who works at night, enter its times, and prepare a set. All of it is a
// draft or an estimate. There is no way from here to turn a routine on, to
// change or remove one, or to confirm anything for the owner, and nothing
// is touched once the business has turned routines on.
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
	// Started means routines run here, so staff can change nothing.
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

// refused reports whether err is about what was typed, so nothing was saved.
func refused(err error) bool {
	var re RoutineError
	return errors.As(err, &re) || errors.Is(err, routines.ErrNoPackage) || errors.Is(err, ErrInvalidInput) || errors.Is(err, ErrForbidden)
}

// SaveStore keeps where the store is, what it has and who works at night,
// as an estimate for the owner to confirm.
func (s SupportRoutines) SaveStore(ctx context.Context, admin string, ws int, place, night string, has []string) error {
	return repository.WithSupportRoutines(ctx, s.Pool, admin, ws, "routines_store_estimated", true, func(w repository.SupportWorkspace) (map[string]any, bool, error) {
		ctx, acct := s.account(ctx, w)
		err := s.Routines.SaveSite(ctx, acct, place, night, has)
		// Record what was kept: SaveSite drops what the library doesn't know.
		var kept []string
		for _, f := range has {
			if _, ok := routines.Features[f]; ok && !slices.Contains(kept, f) {
				kept = append(kept, f)
			}
		}
		slices.Sort(kept)
		return map[string]any{"place": place, "night": night, "has": strings.Join(kept, " ")}, false, err
	})
}

// SaveTimes keeps the shift start times and kitchen hours, as an estimate
// for the owner to confirm. Staff never confirm that a cook stays.
func (s SupportRoutines) SaveTimes(ctx context.Context, admin string, ws int, shifts, open, close string) error {
	return repository.WithSupportRoutines(ctx, s.Pool, admin, ws, "routines_times_estimated", true, func(w repository.SupportWorkspace) (map[string]any, bool, error) {
		ctx, acct := s.account(ctx, w)
		err := s.Routines.SaveSettings(ctx, acct, shifts, open, close, false)
		return map[string]any{"shifts": tidy(shifts), "kitchen": tidy(open) + "-" + tidy(close)}, false, err
	})
}

// Prepare stages a library set as drafts and says how many were new.
func (s SupportRoutines) Prepare(ctx context.Context, admin string, ws int, key string) (int, error) {
	added := 0
	err := repository.WithSupportRoutines(ctx, s.Pool, admin, ws, "routines_prepared", false, func(w repository.SupportWorkspace) (map[string]any, bool, error) {
		ctx, acct := s.account(ctx, w)
		n, err := s.Routines.StagePackage(ctx, acct, key)
		added = n
		// Preparing is several saves. One that fails on our side may leave
		// some drafts behind, and the record says so.
		return map[string]any{"set": key, "added": n}, err != nil && !refused(err), err
	})
	return added, err
}
