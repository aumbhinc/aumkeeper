package services

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// The changes an owner or admin can make to many products at once (#1699).
// None of them can put a product online.
const (
	BulkCategory = "category" // put them all in one category
	BulkOffline  = "offline"  // take them off the online store
	BulkSuggest  = "suggest"  // accept suggested categories
)

// BulkNames is how many names the check page lists.
const BulkNames = 20

// ErrBulkChanged means the products differ from those the owner checked, so
// nothing was changed.
var ErrBulkChanged = errors.New("the products changed since they were checked")

// BulkRequest is a change the owner asked for.
type BulkRequest struct {
	Action string
	// Select says which products, for BulkCategory and BulkOffline: the
	// list's own search, category, family and tab, or ticked IDs.
	Select repository.ProductQuery
	// Category is where BulkCategory puts them.
	Category string
	// Groups are the suggestion keys BulkSuggest accepts.
	Groups []string
}

// BulkMove is how many products go from one category to another.
type BulkMove struct {
	From, To string
	N        int
}

// BulkPlan is what a request would do now.
type BulkPlan struct {
	Total  int      // products chosen
	Names  []string // the first BulkNames of them
	Change int      // how many would change
	Moves  []BulkMove
	// Seen fingerprints the products chosen and what the change reads of
	// each, so a confirmation applies only to what was checked.
	Seen string
	// Released, when set, is why the change is refused: it would stop keeping
	// those products back from publishing.
	Released *repository.Released
}

// CleanCategory tidies a category name as a single edit does, and says what
// is wrong with it, or "".
func CleanCategory(s string) (string, string) {
	s = strings.ToValidUTF8(strings.ReplaceAll(s, "\x00", " "), "\uFFFD")
	p := domain.Product{Category: s}
	normalizeProduct(&p)
	switch {
	case p.Category == "":
		return "", "Choose a category or type a name for a new one."
	case utf8.RuneCountInString(p.Category) > 100:
		return p.Category, "Keep the category under 100 characters."
	}
	return p.Category, ""
}

// planBulk works out the change to products as they are now. targets is each
// product's new category, for the two actions that set one.
func planBulk(action string, products []repository.BulkProduct, targets map[int]string) (BulkPlan, repository.BulkChange) {
	var (
		plan   = BulkPlan{Total: len(products)}
		change = repository.BulkChange{Offline: action == BulkOffline}
		moves  = map[BulkMove]int{}
		lines  = make([]string, 0, len(products))
	)
	byName := slices.Clone(products)
	sort.Slice(byName, func(i, j int) bool {
		a, b := strings.ToLower(byName[i].Name), strings.ToLower(byName[j].Name)
		return a < b || a == b && byName[i].ID < byName[j].ID
	})
	for _, p := range byName[:min(BulkNames, len(byName))] {
		plan.Names = append(plan.Names, p.Name)
	}
	for _, p := range products {
		if action == BulkOffline {
			lines = append(lines, fmt.Sprintf("%d %t", p.ID, p.Online))
			if p.Online {
				change.IDs = append(change.IDs, p.ID)
			}
			continue
		}
		to := targets[p.ID]
		lines = append(lines, fmt.Sprintf("%d %q %q", p.ID, p.Category, to))
		if to != "" && p.Category != to {
			change.IDs = append(change.IDs, p.ID)
			change.Categories = append(change.Categories, to)
			moves[BulkMove{From: p.Category, To: to}]++
		}
	}
	plan.Change = len(change.IDs)
	for m, n := range moves {
		m.N = n
		plan.Moves = append(plan.Moves, m)
	}
	sort.Slice(plan.Moves, func(i, j int) bool {
		a, b := plan.Moves[i], plan.Moves[j]
		if a.N != b.N {
			return a.N > b.N
		}
		return a.From+"\x00"+a.To < b.From+"\x00"+b.To
	})
	slices.Sort(lines)
	sum := sha256.Sum256([]byte(action + "\n" + strings.Join(lines, "\n")))
	plan.Seen = hex.EncodeToString(sum[:16])
	return plan, change
}

// bulkSelection is which products req is about, and their new categories.
func (s *ProductService) bulkSelection(ctx context.Context, workspaceID int, req BulkRequest) (repository.ProductQuery, func([]repository.BulkProduct) map[int]string, error) {
	none := repository.ProductQuery{}
	if workspaceID <= 0 {
		return none, nil, ErrNoWorkspace
	}
	q := req.Select
	clean := func(s string) string { return strings.ReplaceAll(strings.ToValidUTF8(s, "\uFFFD"), "\x00", "\uFFFD") }
	q.Text, q.Category, q.Family = clean(q.Text), clean(q.Category), clean(q.Family)
	switch req.Action {
	case BulkOffline:
		return q, func([]repository.BulkProduct) map[int]string { return nil }, nil
	case BulkCategory:
		to, problem := CleanCategory(req.Category)
		if problem != "" {
			return none, nil, ProductErrors{"category": problem}
		}
		return q, func(products []repository.BulkProduct) map[int]string {
			out := make(map[int]string, len(products))
			for _, p := range products {
				out[p.ID] = to
			}
			return out
		}, nil
	case BulkSuggest:
		groups, _, err := s.SuggestCategories(ctx, workspaceID)
		if err != nil {
			return none, nil, err
		}
		targets := map[int]string{}
		ids := []int{}
		found := 0
		for _, g := range groups {
			if slices.Contains(req.Groups, g.Key) {
				found++
				for _, id := range g.IDs {
					targets[id] = g.Category
					ids = append(ids, id)
				}
			}
		}
		// A group that is gone: what was ticked is no longer what there is.
		if found < len(req.Groups) {
			return none, nil, ErrBulkChanged
		}
		return repository.ProductQuery{IDs: ids}, func([]repository.BulkProduct) map[int]string { return targets }, nil
	}
	return none, nil, fmt.Errorf("unknown bulk action %q", req.Action)
}

// PlanBulk says what req would do. It changes nothing. ProductErrors for a
// bad category name.
func (s *ProductService) PlanBulk(ctx context.Context, workspaceID int, req BulkRequest) (BulkPlan, error) {
	q, targets, err := s.bulkSelection(ctx, workspaceID, req)
	if err != nil {
		return BulkPlan{}, err
	}
	products, err := s.repo.BulkList(ctx, workspaceID, q)
	if err != nil {
		return BulkPlan{}, err
	}
	plan, change := planBulk(req.Action, products, targets(products))
	if plan.Released, err = s.repo.BulkReleased(ctx, workspaceID, change); err != nil {
		return BulkPlan{}, err
	}
	return plan, nil
}

// ApplyBulk makes the change the owner checked (seen is that plan's) and
// returns how many products changed. When nothing is left to change, as after
// a second tap, it returns 0. ErrBulkChanged when the products differ from
// those checked, and *repository.Released when the change would let publishing
// put products online that it now keeps back. Owners and admins only: ErrPricesLocked.
func (s *ProductService) ApplyBulk(ctx context.Context, workspaceID int, req BulkRequest, seen string, by domain.User, canPrice bool) (int, error) {
	if !canPrice {
		return 0, ErrPricesLocked
	}
	q, targets, err := s.bulkSelection(ctx, workspaceID, req)
	if err != nil {
		return 0, err
	}
	return s.repo.BulkApply(ctx, workspaceID, q, by, func(now []repository.BulkProduct) (repository.BulkChange, error) {
		plan, change := planBulk(req.Action, now, targets(now))
		if plan.Change > 0 && plan.Seen != seen {
			return repository.BulkChange{}, ErrBulkChanged
		}
		return change, nil
	})
}
