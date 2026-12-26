package repository

import (
	"context"
	"fmt"
	"time"

	"aumkeeper/internal/domain"
)

// statementEntries is every movement on one customer's account. Void
// invoices never count, and neither do payments or credits on them, the same
// rule the financial reports use. Amounts are signed by effect on the
// balance owed. $1 is the workspace and $2 the customer: both are always
// applied, so a statement can never include another customer's data.
//
// A return only exists for a fully paid invoice and leaves the invoice as it
// was, so a credit (what was returned) is matched by a refund of the money,
// and the account nets to zero.
//
// financial_tender_events also has the money of cancelled orders, whose
// invoices are void, for the drawer and the reports (#1371). The last
// condition leaves it out here: the account never owed for that order.
const statementEntries = `
	SELECT i.issue_date AS d, 1 AS ord, 'invoice' AS kind, i.number AS inv, '' AS note,
	       (i.amount*100)::bigint AS cents, i.id AS rid
	FROM invoices i JOIN orders o ON o.id = i.order_id AND o.workspace_id = i.workspace_id
	WHERE i.workspace_id = $1 AND o.customer_id = $2 AND i.status <> 'void'
	UNION ALL
	SELECT r.reversal_date, 2, 'credit', i.number, r.kind, -(r.net_cents + r.tax_cents), r.id
	FROM sale_reversals r
	JOIN orders o ON o.id = r.order_id
	JOIN invoices i ON i.order_id = o.id AND i.workspace_id = o.workspace_id
	WHERE o.workspace_id = $1 AND o.customer_id = $2 AND i.status <> 'void'
	UNION ALL
	SELECT t.business_date, CASE WHEN t.cents >= 0 THEN 3 ELSE 4 END,
	       CASE WHEN t.cents >= 0 THEN 'payment' ELSE 'refund' END,
	       t.invoice_number, t.method, -t.cents, COALESCE(t.reversal_id, t.payment_id)
	FROM financial_tender_events t
	WHERE t.workspace_id = $1 AND t.customer_id = $2
	  AND NOT EXISTS (SELECT 1 FROM invoices v
	      WHERE v.id = t.invoice_id AND v.workspace_id = t.workspace_id AND v.status = 'void')`

// CustomerStatement returns the account of one customer between from and to
// (both inclusive, as dates). The caller must already have checked that the
// customer belongs to the workspace and that the user may see statements.
func CustomerStatement(ctx context.Context, db CommerceDB, workspaceID, customerID int, from, to time.Time) (domain.CustomerStatement, error) {
	st := domain.CustomerStatement{From: from, To: to}
	fromD, toD := from.Format("2006-01-02"), to.Format("2006-01-02")
	rows, err := db.Query(ctx, `SELECT d, kind, inv, note, cents FROM (`+statementEntries+`) e
		WHERE d >= $3::date AND d <= $4::date ORDER BY d, ord, rid`, workspaceID, customerID, fromD, toD)
	if err != nil {
		return st, fmt.Errorf("customer statement: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var l domain.StatementLine
		if err := rows.Scan(&l.Date, &l.Kind, &l.Invoice, &l.Note, &l.Cents); err != nil {
			return st, fmt.Errorf("scan statement: %w", err)
		}
		st.Lines = append(st.Lines, l)
	}
	if err := rows.Err(); err != nil {
		return st, fmt.Errorf("customer statement: %w", err)
	}
	rows.Close()
	orows, err := db.Query(ctx, `SELECT COALESCE(sum(cents), 0)::bigint FROM (`+statementEntries+`) e WHERE d < $3::date`, workspaceID, customerID, fromD)
	if err != nil {
		return st, fmt.Errorf("customer statement opening: %w", err)
	}
	defer orows.Close()
	if orows.Next() {
		if err := orows.Scan(&st.Opening); err != nil {
			return st, fmt.Errorf("scan opening: %w", err)
		}
	}
	if err := orows.Err(); err != nil {
		return st, fmt.Errorf("customer statement opening: %w", err)
	}
	st.Finish()
	return st, nil
}
