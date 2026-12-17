package repository

import "context"

// StoreCategories lists the categories of workspaceID's published products
// (the ones a store can order and hide in Store Studio, #927). It reads only
// the caller's own workspace and writes nothing.
func StoreCategories(ctx context.Context, db CommerceDB, workspaceID int) ([]string, error) {
	if workspaceID <= 0 {
		return []string{}, nil
	}
	rows, err := db.Query(ctx, `
		SELECT DISTINCT p.category FROM products p
		WHERE p.workspace_id=$1 AND p.online_published AND p.status='active'
		AND p.online_price IS NOT NULL AND p.category <> ''
		ORDER BY 1 LIMIT 50
	`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]string, 0)
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
