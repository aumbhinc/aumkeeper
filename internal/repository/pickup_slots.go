package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// Scheduled pickup times (#531). The owner sets a slot length and how many
// orders one slot takes. Customers choose an open slot that is not full;
// submission checks again and reserves the place under the workspace lock.

// PickupSlotConfig is a store's slot settings. A zero SlotMinutes means
// customers do not choose a time.
type PickupSlotConfig struct {
	SlotMinutes, Capacity int
}

// Enabled reports whether customers choose a time.
func (c PickupSlotConfig) Enabled() bool { return c.SlotMinutes > 0 && c.Capacity > 0 }

var (
	// ErrPickupSlotRequired means the store takes scheduled pickup and the
	// order named no time.
	ErrPickupSlotRequired = errors.New("choose a pickup time")
	// ErrPickupSlotTaken means the chosen time is not offered (past, closed,
	// not on the slot grid) or has no places left. No order was placed.
	ErrPickupSlotTaken = errors.New("pickup time unavailable")
)

type pickupSlotDB interface {
	pickupRows
	QueryRow(context.Context, string, ...any) pgx.Row
}

// PickupSlotConfigFor reads a workspace's slot settings; the zero value
// when none are saved.
func PickupSlotConfigFor(ctx context.Context, db interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, workspaceID int) (PickupSlotConfig, error) {
	var c PickupSlotConfig
	err := db.QueryRow(ctx, `SELECT slot_minutes, capacity FROM storefront_pickup_slots WHERE workspace_id = $1`, workspaceID).Scan(&c.SlotMinutes, &c.Capacity)
	if errors.Is(err, pgx.ErrNoRows) {
		return PickupSlotConfig{}, nil
	}
	return c, err
}

// SavePickupSlots sets the slot length and capacity; slotMinutes 0 turns
// scheduled pickup off. Orders already placed keep their slots.
func SavePickupSlots(ctx context.Context, db txBeginner, workspaceID, slotMinutes, capacity int) error {
	if workspaceID <= 0 || slotMinutes < 0 || (slotMinutes > 0 && (slotMinutes < 5 || slotMinutes > 240 || capacity < 1 || capacity > 100)) {
		return ErrPickupSchedule
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := lockStorefrontRow(ctx, tx, workspaceID); err != nil {
		return err
	}
	if slotMinutes == 0 {
		_, err = tx.Exec(ctx, `DELETE FROM storefront_pickup_slots WHERE workspace_id = $1`, workspaceID)
	} else {
		_, err = tx.Exec(ctx, `INSERT INTO storefront_pickup_slots (workspace_id, slot_minutes, capacity) VALUES ($1, $2, $3)
			ON CONFLICT (workspace_id) DO UPDATE SET slot_minutes = EXCLUDED.slot_minutes, capacity = EXCLUDED.capacity`,
			workspaceID, slotMinutes, capacity)
	}
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// bookedSlots counts, per slot start (unix seconds), the orders holding a
// place from..to. Cancelled orders hold none.
func bookedSlots(ctx context.Context, db pickupRows, workspaceID int, from, to time.Time) (map[int64]int, error) {
	rows, err := db.Query(ctx, `
		SELECT extract(epoch FROM p.slot_start)::bigint, count(*)
		FROM pickup_order_slots p JOIN orders o ON o.id = p.order_id AND o.workspace_id = p.workspace_id
		WHERE p.workspace_id = $1 AND p.slot_start >= $2 AND p.slot_start < $3 AND o.status <> 'cancelled'
		GROUP BY p.slot_start`, workspaceID, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]int{}
	for rows.Next() {
		var at int64
		var n int
		if err := rows.Scan(&at, &n); err != nil {
			return nil, err
		}
		out[at] = n
	}
	return out, rows.Err()
}

// OpenPickupSlots lists the slots a customer can choose at now: future,
// inside pickup hours, not closed and not full. Nil when the store does not
// schedule pickup. Submission decides again under the workspace lock.
func OpenPickupSlots(ctx context.Context, db pickupSlotDB, s Storefront, now time.Time) ([]domain.PickupSlot, PickupSlotConfig, error) {
	cfg, err := PickupSlotConfigFor(ctx, db, s.WorkspaceID)
	if err != nil || !cfg.Enabled() {
		return nil, cfg, err
	}
	sched, err := LoadPickupSchedule(ctx, db, s, now)
	if err != nil {
		return nil, cfg, err
	}
	all := sched.Slots(now, cfg.SlotMinutes)
	if len(all) == 0 {
		return nil, cfg, nil
	}
	booked, err := bookedSlots(ctx, db, s.WorkspaceID, all[0].Start, all[len(all)-1].Start.Add(time.Second))
	if err != nil {
		return nil, cfg, err
	}
	var open []domain.PickupSlot
	for _, sl := range all {
		if booked[sl.Start.Unix()] < cfg.Capacity {
			open = append(open, sl)
		}
	}
	return open, cfg, nil
}

// reservePickupSlot checks that start is an offered slot with a place left
// and records the order's place in it. The caller holds the workspace row
// lock FOR UPDATE, so two orders for the last place cannot both count it.
func reservePickupSlot(ctx context.Context, tx pgx.Tx, store Storefront, cfg PickupSlotConfig, orderID int, start, now time.Time) (domain.PickupSlot, error) {
	sched, err := LoadPickupSchedule(ctx, tx, store, now)
	if err != nil {
		return domain.PickupSlot{}, err
	}
	var slot domain.PickupSlot
	for _, sl := range sched.Slots(now, cfg.SlotMinutes) {
		if sl.Start.Equal(start) {
			slot = sl
			break
		}
	}
	if slot.Start.IsZero() {
		return domain.PickupSlot{}, ErrPickupSlotTaken
	}
	booked, err := bookedSlots(ctx, tx, store.WorkspaceID, slot.Start, slot.Start.Add(time.Second))
	if err != nil {
		return domain.PickupSlot{}, fmt.Errorf("count pickup slot: %w", err)
	}
	if booked[slot.Start.Unix()] >= cfg.Capacity {
		return domain.PickupSlot{}, ErrPickupSlotTaken
	}
	if _, err := tx.Exec(ctx, `INSERT INTO pickup_order_slots (order_id, workspace_id, slot_start, slot_end) VALUES ($1, $2, $3, $4)`,
		orderID, store.WorkspaceID, slot.Start, slot.End); err != nil {
		return domain.PickupSlot{}, fmt.Errorf("reserve pickup slot: %w", err)
	}
	return slot, nil
}

// PickupSlotLabel writes a slot for people, in the slot's own zone:
// "Thursday, Dec 17, 2:00 PM – 2:15 PM".
func PickupSlotLabel(sl domain.PickupSlot) string {
	return sl.Start.Format("Monday, Jan 2, 3:04 PM") + " – " + sl.End.Format("3:04 PM")
}
