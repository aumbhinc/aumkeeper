package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"aumkeeper/internal/domain"
)

// ChecklistRepository stores recurring checklists and their daily ticks.
// Every call is scoped to one workspace.
type ChecklistRepository interface {
	// ForDay returns the workspace's active checklists, each with its
	// active items and whether each was ticked on day.
	ForDay(ctx context.Context, workspaceID int, day time.Time) ([]domain.Checklist, error)
	// Count is how many active checklists the workspace has.
	Count(ctx context.Context, workspaceID int) (int, error)
	// Save creates a checklist (id 0) or renames one and sets its items.
	// Items whose title is unchanged keep their id and today's tick; items
	// no longer listed are archived. Returns the checklist id, or
	// ErrNotFound for another workspace's or an archived checklist.
	Save(ctx context.Context, workspaceID, id int, name string, titles []string) (int, error)
	// Archive hides a checklist; its history is kept.
	Archive(ctx context.Context, workspaceID, id int) error
	// SetTick ticks (done) or unticks an active item for day. ErrNotFound
	// when the item is not an active item of the workspace.
	SetTick(ctx context.Context, workspaceID, itemID int, day time.Time, done bool, userID int, name string) error
	// Handoff passes an unticked active item to the next shift. It returns
	// false, and changes nothing, when that item already has an open
	// handoff. ErrNotFound for an item that is not active in the workspace;
	// ErrAlreadyDone when the item is ticked for day.
	Handoff(ctx context.Context, workspaceID, itemID int, day time.Time, note string, userID int, name string) (bool, error)
	// OpenHandoffs lists the workspace's unresolved handoffs, oldest first.
	OpenHandoffs(ctx context.Context, workspaceID int) ([]domain.Handoff, error)
	// ResolveHandoff marks an open handoff resolved. ErrNotFound when it is
	// another workspace's or already resolved.
	ResolveHandoff(ctx context.Context, workspaceID, id int, userID int, name string) error
}

// ErrAlreadyDone means the checklist item was already ticked for the day.
var ErrAlreadyDone = errors.New("already done")

type checklistRepository struct{ repos *Repositories }

func NewChecklistRepository(r *Repositories) ChecklistRepository {
	return &checklistRepository{repos: r}
}

func (r *checklistRepository) ForDay(ctx context.Context, workspaceID int, day time.Time) ([]domain.Checklist, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT c.id, c.name, c.created_at, i.id, i.title, t.item_id IS NOT NULL, COALESCE(t.done_by_name, ''), COALESCE(t.done_at, 'epoch')
		FROM checklists c
		LEFT JOIN checklist_items i ON i.checklist_id = c.id AND NOT i.archived
		LEFT JOIN checklist_ticks t ON t.item_id = i.id AND t.day = $2::date
		WHERE c.workspace_id = $1 AND NOT c.archived
		ORDER BY c.position, c.id, i.position, i.id
	`, workspaceID, dayString(day))
	if err != nil {
		return nil, fmt.Errorf("list checklists: %w", err)
	}
	defer rows.Close()
	var out []domain.Checklist
	for rows.Next() {
		var cid int
		var cname string
		var added time.Time
		var iid *int
		var title *string
		var it domain.ChecklistItem
		if err := rows.Scan(&cid, &cname, &added, &iid, &title, &it.Done, &it.DoneBy, &it.DoneAt); err != nil {
			return nil, fmt.Errorf("scan checklist: %w", err)
		}
		if len(out) == 0 || out[len(out)-1].ID != cid {
			out = append(out, domain.Checklist{ID: cid, Name: cname, AddedAt: added})
		}
		if iid != nil {
			it.ID, it.Title = *iid, *title
			if !it.Done {
				it.DoneAt = time.Time{}
			}
			c := &out[len(out)-1]
			c.Items = append(c.Items, it)
		}
	}
	return out, rows.Err()
}

func (r *checklistRepository) Count(ctx context.Context, workspaceID int) (int, error) {
	var n int
	err := r.repos.DB.QueryRow(ctx, `SELECT count(*) FROM checklists WHERE workspace_id = $1 AND NOT archived`, workspaceID).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count checklists: %w", err)
	}
	return n, nil
}

func (r *checklistRepository) Save(ctx context.Context, workspaceID, id int, name string, titles []string) (int, error) {
	tx, err := r.repos.DB.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("save checklist: %w", err)
	}
	defer tx.Rollback(ctx)

	if id == 0 {
		err = tx.QueryRow(ctx, `
			INSERT INTO checklists (workspace_id, name, position)
			SELECT $1, $2, COALESCE(MAX(position), 0) + 1 FROM checklists WHERE workspace_id = $1
			RETURNING id`, workspaceID, name).Scan(&id)
	} else {
		err = tx.QueryRow(ctx, `
			UPDATE checklists SET name = $3
			WHERE workspace_id = $1 AND id = $2 AND NOT archived
			RETURNING id`, workspaceID, id, name).Scan(&id)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("save checklist: %w", err)
	}

	// Keep items whose title is unchanged (and their ticks); archive the rest.
	existing := map[string]int{}
	rows, err := tx.Query(ctx, `SELECT id, title FROM checklist_items WHERE checklist_id = $1 AND NOT archived ORDER BY position, id`, id)
	if err != nil {
		return 0, fmt.Errorf("read checklist items: %w", err)
	}
	for rows.Next() {
		var iid int
		var title string
		if err := rows.Scan(&iid, &title); err != nil {
			rows.Close()
			return 0, fmt.Errorf("scan checklist item: %w", err)
		}
		if _, dup := existing[title]; !dup {
			existing[title] = iid
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("read checklist items: %w", err)
	}

	keep := []int{}
	for pos, title := range titles {
		if iid, ok := existing[title]; ok {
			delete(existing, title)
			keep = append(keep, iid)
			if _, err := tx.Exec(ctx, `UPDATE checklist_items SET position = $2 WHERE id = $1`, iid, pos); err != nil {
				return 0, fmt.Errorf("order checklist item: %w", err)
			}
			continue
		}
		var iid int
		if err := tx.QueryRow(ctx, `INSERT INTO checklist_items (checklist_id, title, position) VALUES ($1, $2, $3) RETURNING id`, id, title, pos).Scan(&iid); err != nil {
			return 0, fmt.Errorf("add checklist item: %w", err)
		}
		keep = append(keep, iid)
	}
	if _, err := tx.Exec(ctx, `UPDATE checklist_items SET archived = TRUE WHERE checklist_id = $1 AND NOT archived AND NOT (id = ANY($2::bigint[]))`, id, keep); err != nil {
		return 0, fmt.Errorf("archive checklist items: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("save checklist: %w", err)
	}
	return id, nil
}

func (r *checklistRepository) Archive(ctx context.Context, workspaceID, id int) error {
	tag, err := r.repos.DB.Exec(ctx, `UPDATE checklists SET archived = TRUE WHERE workspace_id = $1 AND id = $2 AND NOT archived`, workspaceID, id)
	if err != nil {
		return fmt.Errorf("archive checklist: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (r *checklistRepository) SetTick(ctx context.Context, workspaceID, itemID int, day time.Time, done bool, userID int, name string) error {
	// The item must be an active item of an active checklist of this workspace.
	var ok bool
	err := r.repos.DB.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM checklist_items i JOIN checklists c ON c.id = i.checklist_id
			WHERE i.id = $2 AND c.workspace_id = $1 AND NOT i.archived AND NOT c.archived)`,
		workspaceID, itemID).Scan(&ok)
	if err != nil {
		return fmt.Errorf("find checklist item: %w", err)
	}
	if !ok {
		return ErrNotFound
	}
	if !done {
		if _, err := r.repos.DB.Exec(ctx, `DELETE FROM checklist_ticks WHERE item_id = $1 AND day = $2::date`, itemID, dayString(day)); err != nil {
			return fmt.Errorf("untick checklist item: %w", err)
		}
		return nil
	}
	var by *int
	if userID > 0 {
		by = &userID
	}
	// A second tick the same day keeps the first person and time.
	if _, err := r.repos.DB.Exec(ctx, `
		INSERT INTO checklist_ticks (item_id, day, done_by, done_by_name)
		VALUES ($1, $2::date, $3, $4)
		ON CONFLICT (item_id, day) DO NOTHING`, itemID, dayString(day), by, name); err != nil {
		return fmt.Errorf("tick checklist item: %w", err)
	}
	return nil
}

// dayString is a business day (midnight UTC) as a SQL date, so the database
// session's time zone cannot shift it.
func dayString(day time.Time) string { return day.UTC().Format("2006-01-02") }
