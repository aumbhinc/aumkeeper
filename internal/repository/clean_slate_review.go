package repository

// The founder approves what he saw, not just an id (#1116). Every table that
// loses rows with a business is read from the database's own foreign keys,
// so a table added later is covered without anyone listing it here. Their
// row counts and row versions make the business's review code; any insert,
// delete or update since the review changes it and the approval no longer
// applies.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Sign-in sessions end with a business but are not its data, and ordinary
// use changes them.
const cleanSlateIgnoredTable = "sessions"

// cascadeEdge is one ON DELETE CASCADE foreign key.
type cascadeEdge struct {
	child, parent         string
	childCols, parentCols []string
}

func columnList(cols []string) string {
	out := make([]string, len(cols))
	for i, c := range cols {
		out[i] = pgx.Identifier{c}.Sanitize()
	}
	return strings.Join(out, ", ")
}

// cascadePredicates gives, for every table whose rows go when workspace $1
// is removed, the condition that picks those rows.
func cascadePredicates(edges []cascadeEdge) map[string]string {
	preds := map[string]string{
		"workspaces": "id = $1",
		// Deleted by deleteWorkspaceTx itself; its foreign keys don't cascade.
		"accounting_lines": "workspace_id = $1",
	}
	// One level of the tree at a time, so a table with a direct key to
	// workspaces uses that one.
	reached := map[string]bool{"workspaces": true}
	for {
		next := map[string][]string{}
		for _, e := range edges {
			if !reached[e.parent] || reached[e.child] {
				continue
			}
			next[e.child] = append(next[e.child], "("+columnList(e.childCols)+") IN (SELECT "+columnList(e.parentCols)+
				" FROM "+pgx.Identifier{e.parent}.Sanitize()+" WHERE "+preds[e.parent]+")")
		}
		if len(next) == 0 {
			return preds
		}
		for table, conds := range next {
			preds[table] = "(" + strings.Join(conds, " OR ") + ")"
			reached[table] = true
		}
	}
}

// review fills b.Tables (rows that would go, by table) and b.ReviewCode.
// Run it in the same transaction as the read of b.
func review(ctx context.Context, tx pgx.Tx, b *CleanSlateBusiness) error {
	rows, err := tx.Query(ctx, `
		SELECT child.relname::text, parent.relname::text,
		  ARRAY(SELECT a.attname::text FROM unnest(c.conkey) WITH ORDINALITY k(n, i)
		        JOIN pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = k.n ORDER BY k.i),
		  ARRAY(SELECT a.attname::text FROM unnest(c.confkey) WITH ORDINALITY k(n, i)
		        JOIN pg_attribute a ON a.attrelid = c.confrelid AND a.attnum = k.n ORDER BY k.i)
		FROM pg_constraint c
		JOIN pg_class child ON child.oid = c.conrelid
		JOIN pg_class parent ON parent.oid = c.confrelid
		WHERE c.contype = 'f' AND c.confdeltype = 'c'
		  AND c.connamespace = (SELECT relnamespace FROM pg_class WHERE oid = 'workspaces'::regclass)
		ORDER BY 1, 2, c.conname`)
	if err != nil {
		return fmt.Errorf("clean slate review: %w", err)
	}
	var edges []cascadeEdge
	for rows.Next() {
		var e cascadeEdge
		if err := rows.Scan(&e.child, &e.parent, &e.childCols, &e.parentCols); err != nil {
			rows.Close()
			return fmt.Errorf("clean slate review: %w", err)
		}
		edges = append(edges, e)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("clean slate review: %w", err)
	}

	preds := cascadePredicates(edges)
	delete(preds, cleanSlateIgnoredTable)
	tables := make([]string, 0, len(preds))
	for t := range preds {
		tables = append(tables, t)
	}
	sort.Strings(tables)
	parts := make([]string, len(tables))
	for i, t := range tables {
		// Names come from the catalog. xmin changes whenever a row does.
		parts[i] = "SELECT '" + strings.ReplaceAll(t, "'", "''") + "'::text, count(*), COALESCE(sum(xmin::text::bigint), 0)::text FROM " +
			pgx.Identifier{t}.Sanitize() + " WHERE " + preds[t]
	}
	rows, err = tx.Query(ctx, strings.Join(parts, " UNION ALL ")+" ORDER BY 1", b.ID)
	if err != nil {
		return fmt.Errorf("clean slate review: %w", err)
	}
	defer rows.Close()
	h := sha256.New()
	fmt.Fprintf(h, "%d\n%q\n%t\n%s\n", b.ID, b.Name, b.Unclaimed, b.SubscriptionStatus)
	b.Tables = map[string]int{}
	for rows.Next() {
		var table, versions string
		var n int
		if err := rows.Scan(&table, &n, &versions); err != nil {
			return fmt.Errorf("clean slate review: %w", err)
		}
		if n == 0 {
			continue
		}
		b.Tables[table] = n
		fmt.Fprintf(h, "%s %d %s\n", table, n, versions)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("clean slate review: %w", err)
	}
	b.ReviewCode = hex.EncodeToString(h.Sum(nil))[:ReviewCodeLength]
	return nil
}
