package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// CustomerDocumentRepository stores customers' documents and the links
// that let customers upload them.
type CustomerDocumentRepository interface {
	List(ctx context.Context, workspaceID, customerID int) ([]domain.CustomerDocument, error)
	// ResaleFor returns resale certificates (no file data) for the given
	// customers, grouped by customer.
	ResaleFor(ctx context.Context, workspaceID int, customerIDs []int) (map[int][]domain.CustomerDocument, error)
	// Add stores a document for a customer of the workspace; ErrNotFound
	// if the customer is not theirs.
	Add(ctx context.Context, d domain.CustomerDocument, data []byte, userID int) (int, error)
	File(ctx context.Context, workspaceID, customerID, id int) (domain.CustomerDocument, []byte, error)
	SetVerified(ctx context.Context, workspaceID, customerID, id, userID int, verified bool) error
	Delete(ctx context.Context, workspaceID, customerID, id int) error

	CreateRequest(ctx context.Context, r domain.CustomerDocRequest, tokenHash []byte, userID int) (int, error)
	Requests(ctx context.Context, workspaceID, customerID int, now time.Time) ([]domain.CustomerDocRequest, error)
	CancelRequest(ctx context.Context, workspaceID, customerID, id int) error
	// RequestByToken returns a live request with the business and
	// customer names; ErrNotFound when unknown, cancelled or expired.
	RequestByToken(ctx context.Context, tokenHash []byte, now time.Time) (domain.CustomerDocRequest, string, string, error)
	// AddFromRequest stores a document a customer uploaded through a live
	// request for one of the kinds it asked for.
	AddFromRequest(ctx context.Context, requestID int, d domain.CustomerDocument, data []byte, now time.Time) (int, error)
}

type customerDocumentRepository struct{ repos *Repositories }

func NewCustomerDocumentRepository(repos *Repositories) CustomerDocumentRepository {
	return &customerDocumentRepository{repos: repos}
}

const customerDocColumns = `id, workspace_id, customer_id, kind, title, number, issuing_state, expires_on,
	file_name, content_type, size, source, verified_at, created_at`

func scanCustomerDoc(row pgx.Row) (domain.CustomerDocument, error) {
	var d domain.CustomerDocument
	err := row.Scan(&d.ID, &d.WorkspaceID, &d.CustomerID, &d.Kind, &d.Title, &d.Number, &d.IssuingState, &d.ExpiresOn,
		&d.FileName, &d.ContentType, &d.Size, &d.Source, &d.VerifiedAt, &d.CreatedAt)
	return d, err
}

func (r *customerDocumentRepository) list(ctx context.Context, query string, args ...any) ([]domain.CustomerDocument, error) {
	rows, err := r.repos.DB.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list customer documents: %w", err)
	}
	defer rows.Close()
	var out []domain.CustomerDocument
	for rows.Next() {
		d, err := scanCustomerDoc(rows)
		if err != nil {
			return nil, fmt.Errorf("scan customer document: %w", err)
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (r *customerDocumentRepository) List(ctx context.Context, workspaceID, customerID int) ([]domain.CustomerDocument, error) {
	return r.list(ctx, `SELECT `+customerDocColumns+` FROM customer_documents
		WHERE workspace_id = $1 AND customer_id = $2
		ORDER BY array_position(ARRAY['resale_certificate','business_license','tax_id','w9','credit_application','other'], kind),
		         created_at DESC, id DESC`, workspaceID, customerID)
}

func (r *customerDocumentRepository) ResaleFor(ctx context.Context, workspaceID int, customerIDs []int) (map[int][]domain.CustomerDocument, error) {
	docs, err := r.list(ctx, `SELECT `+customerDocColumns+` FROM customer_documents
		WHERE workspace_id = $1 AND customer_id = ANY($2::bigint[]) AND kind = 'resale_certificate'`, workspaceID, customerIDs)
	if err != nil {
		return nil, err
	}
	out := make(map[int][]domain.CustomerDocument)
	for _, d := range docs {
		out[d.CustomerID] = append(out[d.CustomerID], d)
	}
	return out, nil
}

func (r *customerDocumentRepository) Add(ctx context.Context, d domain.CustomerDocument, data []byte, userID int) (int, error) {
	var id int
	err := r.repos.DB.QueryRow(ctx, `
		INSERT INTO customer_documents (workspace_id, customer_id, kind, title, number, issuing_state, expires_on,
		                                file_name, content_type, data, size, source, uploaded_by)
		SELECT $1, c.id, $3, $4, $5, $6, $7, $8, $9, $10, $11, 'business', $12
		FROM customers c WHERE c.workspace_id = $1 AND c.id = $2
		RETURNING id`, d.WorkspaceID, d.CustomerID, d.Kind, d.Title, d.Number, d.IssuingState, d.ExpiresOn,
		d.FileName, d.ContentType, data, len(data), nullIfZero(userID)).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("add customer document: %w", err)
	}
	return id, nil
}

func (r *customerDocumentRepository) File(ctx context.Context, workspaceID, customerID, id int) (domain.CustomerDocument, []byte, error) {
	var data []byte
	var d domain.CustomerDocument
	err := r.repos.DB.QueryRow(ctx, `SELECT `+customerDocColumns+`, data FROM customer_documents
		WHERE workspace_id = $1 AND customer_id = $2 AND id = $3`, workspaceID, customerID, id).Scan(
		&d.ID, &d.WorkspaceID, &d.CustomerID, &d.Kind, &d.Title, &d.Number, &d.IssuingState, &d.ExpiresOn,
		&d.FileName, &d.ContentType, &d.Size, &d.Source, &d.VerifiedAt, &d.CreatedAt, &data)
	if errors.Is(err, pgx.ErrNoRows) {
		return d, nil, ErrNotFound
	}
	if err != nil {
		return d, nil, fmt.Errorf("customer document file: %w", err)
	}
	return d, data, nil
}

func (r *customerDocumentRepository) SetVerified(ctx context.Context, workspaceID, customerID, id, userID int, verified bool) error {
	tag, err := r.repos.DB.Exec(ctx, `
		UPDATE customer_documents
		SET verified_at = CASE WHEN $4 THEN NOW() ELSE NULL END,
		    verified_by = CASE WHEN $4 THEN $5::bigint ELSE NULL END
		WHERE workspace_id = $1 AND customer_id = $2 AND id = $3`, workspaceID, customerID, id, verified, nullIfZero(userID))
	if err != nil {
		return fmt.Errorf("verify customer document: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (r *customerDocumentRepository) Delete(ctx context.Context, workspaceID, customerID, id int) error {
	tag, err := r.repos.DB.Exec(ctx, `DELETE FROM customer_documents WHERE workspace_id = $1 AND customer_id = $2 AND id = $3`,
		workspaceID, customerID, id)
	if err != nil {
		return fmt.Errorf("delete customer document: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (r *customerDocumentRepository) CreateRequest(ctx context.Context, q domain.CustomerDocRequest, tokenHash []byte, userID int) (int, error) {
	var id int
	err := r.repos.DB.QueryRow(ctx, `
		INSERT INTO customer_document_requests (workspace_id, customer_id, token_hash, kinds, message, expires_at, created_by)
		SELECT $1, c.id, $3, $4, $5, $6, $7 FROM customers c WHERE c.workspace_id = $1 AND c.id = $2
		RETURNING id`, q.WorkspaceID, q.CustomerID, tokenHash, q.Kinds, q.Message, q.ExpiresAt, nullIfZero(userID)).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("create document request: %w", err)
	}
	return id, nil
}

func (r *customerDocumentRepository) Requests(ctx context.Context, workspaceID, customerID int, now time.Time) ([]domain.CustomerDocRequest, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT id, workspace_id, customer_id, kinds, message, expires_at, created_at, last_upload_at
		FROM customer_document_requests
		WHERE workspace_id = $1 AND customer_id = $2 AND cancelled_at IS NULL AND expires_at > $3
		ORDER BY created_at DESC, id DESC`, workspaceID, customerID, now)
	if err != nil {
		return nil, fmt.Errorf("list document requests: %w", err)
	}
	defer rows.Close()
	var out []domain.CustomerDocRequest
	for rows.Next() {
		var q domain.CustomerDocRequest
		if err := rows.Scan(&q.ID, &q.WorkspaceID, &q.CustomerID, &q.Kinds, &q.Message, &q.ExpiresAt, &q.CreatedAt, &q.LastUploadAt); err != nil {
			return nil, fmt.Errorf("scan document request: %w", err)
		}
		out = append(out, q)
	}
	return out, rows.Err()
}

func (r *customerDocumentRepository) CancelRequest(ctx context.Context, workspaceID, customerID, id int) error {
	tag, err := r.repos.DB.Exec(ctx, `
		UPDATE customer_document_requests SET cancelled_at = NOW()
		WHERE workspace_id = $1 AND customer_id = $2 AND id = $3 AND cancelled_at IS NULL`, workspaceID, customerID, id)
	if err != nil {
		return fmt.Errorf("cancel document request: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (r *customerDocumentRepository) RequestByToken(ctx context.Context, tokenHash []byte, now time.Time) (domain.CustomerDocRequest, string, string, error) {
	var q domain.CustomerDocRequest
	var business, first, last, company string
	err := r.repos.DB.QueryRow(ctx, `
		SELECT q.id, q.workspace_id, q.customer_id, q.kinds, q.message, q.expires_at, q.created_at, q.last_upload_at,
		       w.name, c.first_name, c.last_name, c.company
		FROM customer_document_requests q
		JOIN workspaces w ON w.id = q.workspace_id
		JOIN customers c ON c.id = q.customer_id AND c.workspace_id = q.workspace_id
		WHERE q.token_hash = $1 AND q.cancelled_at IS NULL AND q.expires_at > $2`, tokenHash, now).Scan(
		&q.ID, &q.WorkspaceID, &q.CustomerID, &q.Kinds, &q.Message, &q.ExpiresAt, &q.CreatedAt, &q.LastUploadAt,
		&business, &first, &last, &company)
	if errors.Is(err, pgx.ErrNoRows) {
		return q, "", "", ErrNotFound
	}
	if err != nil {
		return q, "", "", fmt.Errorf("document request by token: %w", err)
	}
	name := company
	if name == "" {
		name = trimJoin(first, last)
	}
	return q, business, name, nil
}

func (r *customerDocumentRepository) AddFromRequest(ctx context.Context, requestID int, d domain.CustomerDocument, data []byte, now time.Time) (int, error) {
	var id int
	err := r.repos.DB.QueryRow(ctx, `
		WITH q AS (
			UPDATE customer_document_requests SET last_upload_at = $2
			WHERE id = $1 AND cancelled_at IS NULL AND expires_at > $2 AND $3 = ANY(kinds)
			RETURNING workspace_id, customer_id
		)
		INSERT INTO customer_documents (workspace_id, customer_id, kind, title, number, issuing_state, expires_on,
		                                file_name, content_type, data, size, source)
		SELECT q.workspace_id, q.customer_id, $3, $4, $5, $6, $7, $8, $9, $10, $11, 'customer' FROM q
		RETURNING id`, requestID, now, d.Kind, d.Title, d.Number, d.IssuingState, d.ExpiresOn,
		d.FileName, d.ContentType, data, len(data)).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("add customer document from request: %w", err)
	}
	return id, nil
}
