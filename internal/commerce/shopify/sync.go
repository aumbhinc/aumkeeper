package shopify

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
)

func associatedData(workspaceID int, shop string) []byte {
	return []byte(fmt.Sprintf("shopify:%d:%s", workspaceID, shop))
}

func seal(key []byte, workspaceID int, shop, token string) ([]byte, error) {
	if len(key) != 32 {
		return nil, errors.New("shopify: encryption requires a 32-byte key")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return gcm.Seal(nonce, nonce, []byte(token), associatedData(workspaceID, shop)), nil
}

func unseal(key []byte, workspaceID int, shop string, data []byte) (string, error) {
	if len(key) != 32 {
		return "", errors.New("invalid Shopify encryption key")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	if len(data) < gcm.NonceSize() {
		return "", errors.New("invalid encrypted credential")
	}
	plain, err := gcm.Open(nil, data[:gcm.NonceSize()], data[gcm.NonceSize():], associatedData(workspaceID, shop))
	return string(plain), err
}

// SaveConnection accepts a token obtained through an authorized installation.
// OAuth installation and authenticated HTTP handlers are separate integration work.
func SaveConnection(ctx context.Context, db *pgxpool.Pool, key []byte, workspaceID, userID int, shop, token string) error {
	if _, err := NewClient(shop, token); err != nil {
		return err
	}
	data, err := seal(key, workspaceID, shop, token)
	if err != nil {
		return err
	}
	tag, err := db.Exec(ctx, `INSERT INTO shopify_connections (workspace_id, shop, encrypted_token)
SELECT $1, $3, $4 WHERE EXISTS (SELECT 1 FROM workspace_members WHERE workspace_id=$1 AND user_id=$2 AND role='owner')
ON CONFLICT (workspace_id, shop) DO UPDATE SET encrypted_token=EXCLUDED.encrypted_token`, workspaceID, userID, shop, data)
	if err == nil && tag.RowsAffected() != 1 {
		return errors.New("shopify: connection not authorized")
	}
	return err
}

// SyncProducts stages one page at a time without mutating Shopify or native stock.
func SyncProducts(ctx context.Context, db *pgxpool.Pool, key []byte, workspaceID, userID int, shop string, cursor *string) (Page, error) {
	var data []byte
	err := db.QueryRow(ctx, `SELECT encrypted_token FROM shopify_connections WHERE workspace_id=$1 AND shop=$3
AND EXISTS (SELECT 1 FROM workspace_members WHERE workspace_id=$1 AND user_id=$2 AND role='owner')`, workspaceID, userID, shop).Scan(&data)
	if err != nil {
		return Page{}, errors.New("shopify: connection unavailable")
	}
	token, err := unseal(key, workspaceID, shop, data)
	if err != nil {
		return Page{}, errors.New("shopify: credential unavailable")
	}
	client, err := NewClient(shop, token)
	if err != nil {
		return Page{}, err
	}
	page, err := client.Products(ctx, cursor)
	if err != nil {
		return Page{}, err
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return Page{}, err
	}
	defer tx.Rollback(ctx)
	for _, product := range page.Nodes {
		if product.ID == "" {
			return Page{}, errors.New("missing external product ID")
		}
		tag, err := tx.Exec(ctx, `INSERT INTO shopify_product_snapshots (workspace_id, shop, external_id, title)
SELECT $1,$3,$4,$5 WHERE EXISTS (SELECT 1 FROM workspace_members WHERE workspace_id=$1 AND user_id=$2 AND role='owner')
ON CONFLICT (workspace_id, shop, external_id) DO UPDATE SET title=EXCLUDED.title, synced_at=NOW()`, workspaceID, userID, shop, product.ID, product.Title)
		if err != nil {
			return Page{}, err
		}
		if tag.RowsAffected() != 1 {
			return Page{}, errors.New("shopify: synchronization not authorized")
		}
	}
	return page, tx.Commit(ctx)
}
