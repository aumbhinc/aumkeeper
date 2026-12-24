package services

import (
	"context"
	"errors"
	"testing"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

type scopedPDFRepo struct {
	fakeInvoiceRepo
	requested int
}

func (f *scopedPDFRepo) List(_ context.Context, workspaceID, _ int, _ ...int) ([]domain.Invoice, error) {
	f.requested = workspaceID
	if workspaceID == 1 {
		return []domain.Invoice{{ID: 42, WorkspaceID: 1, Number: 1}}, nil
	}
	return nil, nil
}

func TestInvoicePDFRejectsForeignInvoice(t *testing.T) {
	repo := &scopedPDFRepo{}
	svc := NewInvoiceService(repo, nil)
	result, err := svc.InvoicePDF(context.Background(), 2, 42, "Other business")
	if !errors.Is(err, repository.ErrNotFound) || len(result.PDF) != 0 || result.FileName != "" || repo.requested != 2 {
		t.Fatalf("foreign PDF: %+v, error %v, workspace %d", result, err, repo.requested)
	}
}
