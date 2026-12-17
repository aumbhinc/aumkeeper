package aum

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
)

// Refusals (#915). A request the executor turns away never gets an
// execution row, so it used to leave no trace: a removed member retrying
// with an old session, a member asking for an owner's tool, a business
// whose plan no longer includes Aum, a revoked specialist, or a tool name
// the model made up. Execute and Cancel now record each refusal with the
// business that was asked, who asked and for what. The input is never
// stored: it may be exactly what the person was not allowed to send.
//
// Recording is best effort and never changes the answer: a refusal whose
// record fails is still a refusal.

// Refusal actions and reasons, as stored in aum_refusals.
const (
	RefusedRun    = "run"
	RefusedCancel = "cancel"

	ReasonDenied      = "denied"
	ReasonUnknownTool = "unknown_tool"
)

// Refusal is one request the executor turned away.
type Refusal struct {
	WorkspaceID int
	UserID      int
	Action      string
	Tool        string
	Reason      string
	At          time.Time
}

// RefusalRecorder is a Store that keeps refusals. PGStore is one; a store
// without it records nothing.
type RefusalRecorder interface {
	RecordRefusal(ctx context.Context, r Refusal) error
}

// Execute runs tool name for actor with input, once per key, and records
// the request if it is refused.
func (e *Executor) Execute(ctx context.Context, actor Actor, name, key string, input json.RawMessage) (Result, error) {
	res, err := e.execute(ctx, actor, name, key, input)
	if err != nil {
		e.recordRefusal(ctx, actor, RefusedRun, name, err)
	}
	return res, err
}

// Cancel stops a running request. The person who asked, or an owner or
// admin, may cancel. A finished request is returned unchanged. A refused
// cancel is recorded.
func (e *Executor) Cancel(ctx context.Context, actor Actor, key string) (Result, error) {
	res, err := e.cancel(ctx, actor, key)
	if err != nil {
		e.recordRefusal(ctx, actor, RefusedCancel, "", err)
	}
	return res, err
}

// refusalReason says whether err is a refusal, and which.
func refusalReason(err error) (string, bool) {
	switch {
	case errors.Is(err, ErrDenied):
		return ReasonDenied, true
	case errors.Is(err, ErrUnknownTool):
		return ReasonUnknownTool, true
	}
	return "", false
}

func (e *Executor) recordRefusal(ctx context.Context, actor Actor, action, tool string, err error) {
	reason, ok := refusalReason(err)
	if !ok || actor.WorkspaceID <= 0 {
		return
	}
	rec, ok := e.Store.(RefusalRecorder)
	if !ok {
		return
	}
	r := Refusal{WorkspaceID: actor.WorkspaceID, UserID: actor.UserID, Action: action,
		Tool: refusedToolName(tool), Reason: reason, At: e.now()}
	if rerr := rec.RecordRefusal(context.WithoutCancel(ctx), r); rerr != nil {
		log.Printf("⚠️ aum: recording a refused %s (workspace %d): %v", action, actor.WorkspaceID, rerr)
	}
}

// refusedToolName keeps a tool name as asked, for the record, but only
// printable ASCII and at most 64 characters: an unknown name came from
// the model or the client.
func refusedToolName(name string) string {
	name = strings.Map(func(r rune) rune {
		if r > unicode.MaxASCII || !unicode.IsPrint(r) {
			return '?'
		}
		return r
	}, name)
	if len(name) > 64 {
		name = name[:64]
	}
	return name
}

// RecordRefusal implements RefusalRecorder. A business or person that does
// not exist (an actor made up by a caller) is not recorded against anyone:
// the row needs a real business, and an unknown person is stored as none.
func (s *PGStore) RecordRefusal(ctx context.Context, r Refusal) error {
	_, err := s.Pool.Exec(ctx, `INSERT INTO aum_refusals (workspace_id, user_id, action, tool, reason, created_at)
		SELECT w.id, (SELECT u.id FROM users u WHERE u.id = $2), $3, $4, $5, $6
		FROM workspaces w WHERE w.id = $1`,
		r.WorkspaceID, r.UserID, r.Action, r.Tool, r.Reason, r.At)
	return err
}

// Refusals lists a business's most recent refusals, newest first.
func (s *PGStore) Refusals(ctx context.Context, workspaceID, limit int) ([]Refusal, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := s.Pool.Query(ctx, `SELECT workspace_id, COALESCE(user_id, 0), action, tool, reason, created_at
		FROM aum_refusals WHERE workspace_id = $1 ORDER BY created_at DESC, id DESC LIMIT $2`, workspaceID, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Refusal, error) {
		var r Refusal
		err := row.Scan(&r.WorkspaceID, &r.UserID, &r.Action, &r.Tool, &r.Reason, &r.At)
		return r, err
	})
}
