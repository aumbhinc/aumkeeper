package conversation

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Store keeps conversations in Postgres (aum_conversations and
// aum_conversation_messages). Every statement that reads or changes a
// conversation filters by the business and the person, so another
// person's id finds nothing and changes nothing. A conversation's rows
// reference the person's membership, so they cannot outlive it.
type Store struct {
	Pool *pgxpool.Pool
}

// NewStore returns a store on pool.
func NewStore(pool *pgxpool.Pool) *Store { return &Store{Pool: pool} }

const columns = `c.id, c.workspace_id, c.user_id, c.title,
	(SELECT count(*) FROM aum_conversation_messages m
		WHERE m.workspace_id = c.workspace_id AND m.user_id = c.user_id AND m.conversation_id = c.id)::int,
	c.created_at, c.updated_at, c.last_activity_at`

// owned is the condition for the person's own conversation ($1 business,
// $2 person, $3 conversation).
const owned = `c.workspace_id = $1 AND c.user_id = $2 AND c.id = $3`

func scan(row pgx.Row) (Conversation, error) {
	var c Conversation
	err := row.Scan(&c.ID, &c.WorkspaceID, &c.UserID, &c.Title, &c.Messages, &c.CreatedAt, &c.UpdatedAt, &c.LastActivityAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Conversation{}, ErrNotFound
	}
	return c, err
}

// Create starts a conversation for the person. It returns ErrDenied when
// they are not a member of the business, and ErrFull when they already
// keep MaxConversations there.
func (s *Store) Create(ctx context.Context, p Person, title string, now time.Time) (Conversation, error) {
	if !p.valid() {
		return Conversation{}, ErrDenied
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return Conversation{}, err
	}
	defer tx.Rollback(ctx)

	// Locking the membership row checks it, keeps a removal from
	// committing meanwhile, and lines up one person's creates so the cap
	// is counted atomically.
	var one int
	err = tx.QueryRow(ctx, `SELECT 1 FROM workspace_members WHERE workspace_id = $1 AND user_id = $2 FOR NO KEY UPDATE`,
		p.WorkspaceID, p.UserID).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return Conversation{}, ErrDenied
	}
	if err != nil {
		return Conversation{}, err
	}
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM aum_conversations WHERE workspace_id = $1 AND user_id = $2`,
		p.WorkspaceID, p.UserID).Scan(&n); err != nil {
		return Conversation{}, err
	}
	if n >= MaxConversations {
		return Conversation{}, ErrFull
	}
	c, err := scan(tx.QueryRow(ctx, `INSERT INTO aum_conversations AS c
		(workspace_id, user_id, title, created_at, updated_at, last_activity_at)
		VALUES ($1, $2, $3, $4, $4, $4)
		RETURNING `+columns, p.WorkspaceID, p.UserID, cleanTitle(title), now))
	if err != nil {
		return Conversation{}, err
	}
	return c, tx.Commit(ctx)
}

// Append adds a message to the person's conversation and marks it active.
// Someone else's conversation, or a missing one, gives ErrNotFound.
func (s *Store) Append(ctx context.Context, p Person, id int64, role Role, body string, now time.Time) (Message, error) {
	if err := checkMessage(role, body); err != nil {
		return Message{}, err
	}
	if !p.valid() {
		return Message{}, ErrNotFound
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return Message{}, err
	}
	defer tx.Rollback(ctx)

	// The update locks the conversation, so appends to it run one at a
	// time and the cap below holds.
	var got int64
	err = tx.QueryRow(ctx, `UPDATE aum_conversations c
		SET last_activity_at = GREATEST(c.last_activity_at, $4), updated_at = $4
		WHERE `+owned+` RETURNING c.id`, p.WorkspaceID, p.UserID, id, now).Scan(&got)
	if errors.Is(err, pgx.ErrNoRows) {
		return Message{}, ErrNotFound
	}
	if err != nil {
		return Message{}, err
	}
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM aum_conversation_messages
		WHERE workspace_id = $1 AND user_id = $2 AND conversation_id = $3`, p.WorkspaceID, p.UserID, id).Scan(&n); err != nil {
		return Message{}, err
	}
	if n >= MaxMessages {
		return Message{}, ErrFull
	}
	m := Message{ConversationID: id, Role: role, Body: body}
	if err := tx.QueryRow(ctx, `INSERT INTO aum_conversation_messages
		(conversation_id, workspace_id, user_id, role, body, created_at)
		VALUES ($1, $2, $3, $4, $5, $6) RETURNING id, created_at`,
		id, p.WorkspaceID, p.UserID, string(role), body, now).Scan(&m.ID, &m.CreatedAt); err != nil {
		return Message{}, err
	}
	return m, tx.Commit(ctx)
}

// List returns the person's conversations in the business, most recently
// active first, without their messages. limit <= 0 means DefaultListLimit.
func (s *Store) List(ctx context.Context, p Person, limit int) ([]Conversation, error) {
	if !p.valid() {
		return nil, nil
	}
	if limit <= 0 || limit > MaxListLimit {
		limit = DefaultListLimit
	}
	rows, err := s.Pool.Query(ctx, `SELECT `+columns+` FROM aum_conversations c
		WHERE c.workspace_id = $1 AND c.user_id = $2
		ORDER BY c.last_activity_at DESC, c.id DESC LIMIT $3`, p.WorkspaceID, p.UserID, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Conversation, error) { return scan(r) })
}

// Get returns the person's conversation with its messages, oldest first.
func (s *Store) Get(ctx context.Context, p Person, id int64) (Conversation, []Message, error) {
	if !p.valid() {
		return Conversation{}, nil, ErrNotFound
	}
	// One snapshot, so the count and the messages agree.
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return Conversation{}, nil, err
	}
	defer tx.Rollback(ctx)
	c, err := scan(tx.QueryRow(ctx, `SELECT `+columns+` FROM aum_conversations c WHERE `+owned,
		p.WorkspaceID, p.UserID, id))
	if err != nil {
		return Conversation{}, nil, err
	}
	rows, err := tx.Query(ctx, `SELECT id, conversation_id, role, body, created_at FROM aum_conversation_messages
		WHERE workspace_id = $1 AND user_id = $2 AND conversation_id = $3 ORDER BY id`, p.WorkspaceID, p.UserID, id)
	if err != nil {
		return Conversation{}, nil, err
	}
	msgs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Message, error) {
		var m Message
		var role string
		err := r.Scan(&m.ID, &m.ConversationID, &role, &m.Body, &m.CreatedAt)
		m.Role = Role(role)
		return m, err
	})
	if err != nil {
		return Conversation{}, nil, err
	}
	return c, msgs, tx.Commit(ctx)
}

// Delete removes the person's conversation and its messages. Someone
// else's conversation, or a missing one, gives ErrNotFound and is left as
// it was.
func (s *Store) Delete(ctx context.Context, p Person, id int64) error {
	if !p.valid() {
		return ErrNotFound
	}
	tag, err := s.Pool.Exec(ctx, `DELETE FROM aum_conversations c WHERE `+owned, p.WorkspaceID, p.UserID, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteAll removes every conversation the person keeps in the business
// and returns how many there were. Their conversations in other businesses
// stay.
func (s *Store) DeleteAll(ctx context.Context, p Person) (int64, error) {
	if !p.valid() {
		return 0, nil
	}
	tag, err := s.Pool.Exec(ctx, `DELETE FROM aum_conversations WHERE workspace_id = $1 AND user_id = $2`,
		p.WorkspaceID, p.UserID)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// Purge removes, across all businesses, up to limit conversations with no
// activity since before cutoff, oldest first, and returns how many it
// removed. Run it from a scheduled job until it returns fewer than limit.
// limit <= 0 means DefaultPurgeBatch.
func (s *Store) Purge(ctx context.Context, cutoff time.Time, limit int) (int64, error) {
	if limit <= 0 {
		limit = DefaultPurgeBatch
	}
	tag, err := s.Pool.Exec(ctx, `DELETE FROM aum_conversations WHERE id IN (
		SELECT id FROM aum_conversations WHERE last_activity_at < $1
		ORDER BY last_activity_at LIMIT $2 FOR UPDATE SKIP LOCKED)`, cutoff, limit)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// PurgeExpired removes conversations idle for longer than retention
// (DefaultRetention when retention <= 0), in batches, and returns how many
// it removed.
func (s *Store) PurgeExpired(ctx context.Context, now time.Time, retention time.Duration) (int64, error) {
	if retention <= 0 {
		retention = DefaultRetention
	}
	cutoff := now.Add(-retention)
	var total int64
	for {
		n, err := s.Purge(ctx, cutoff, DefaultPurgeBatch)
		total += n
		if err != nil || n < DefaultPurgeBatch {
			return total, err
		}
	}
}

// RunRetention purges expired conversations now and then every interval
// until ctx ends. A failed run is logged and tried again at the next tick.
func (s *Store) RunRetention(ctx context.Context, every, retention time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if n, err := s.PurgeExpired(ctx, time.Now(), retention); err != nil {
			if ctx.Err() != nil {
				return
			}
			log.Printf("aum conversations: retention purge: %v", err)
		} else if n > 0 {
			log.Printf("aum conversations: purged %d past retention", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
