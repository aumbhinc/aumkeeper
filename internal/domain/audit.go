package domain

import (
	"context"
	"time"
)

type auditActorKey struct{}

type AuditActor struct {
	UserID int
	Source string
}

func WithAuditActor(ctx context.Context, actor AuditActor) context.Context {
	return context.WithValue(ctx, auditActorKey{}, actor)
}

func AuditActorFrom(ctx context.Context) AuditActor {
	actor, _ := ctx.Value(auditActorKey{}).(AuditActor)
	return actor
}

type AuditEvent struct {
	ID         int64
	RecordedAt time.Time
	Actor      string
	Subject    string
	SubjectID  int64
	Action     string
	Fields     []string
}
