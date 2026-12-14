package assistant

import (
	"context"
	"errors"
	"time"

	"aumkeeper/internal/domain"
)

// PurchaseProposal is an immutable quote stored by the server.
type PurchaseProposal struct {
	ID          string
	WorkspaceID int
	ProductID   int
	Quantity    int64
	CostCents   int64
	Version     int64
	ExpiresAt   time.Time
}

// PurchaseApprovalStore must atomically compare the stored version, expiry,
// workspace, current quote and budget, record approval and reserve funds.
// Repeated approvals must not create duplicate reservations or orders.
type PurchaseApprovalStore interface {
	ApprovePurchase(ctx context.Context, workspaceID, ownerID int, proposalID string, version int64) error
}

// ApprovePurchaseProposal accepts only a reference to a server-stored quote.
// The store must independently enforce current owner membership and expiry.
func ApprovePurchaseProposal(ctx context.Context, actor Actor, store PurchaseApprovalStore, proposalID string, version int64) error {
	if actor.WorkspaceID <= 0 || actor.UserID <= 0 || actor.Role != domain.RoleOwner || store == nil || proposalID == "" || len(proposalID) > 128 || version <= 0 {
		return errors.New("assistant: purchase approval denied")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return store.ApprovePurchase(ctx, actor.WorkspaceID, actor.UserID, proposalID, version)
}
