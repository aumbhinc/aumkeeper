package services

import (
	"context"
	"log"
	"time"

	"aumkeeper/internal/repository"
)

// RunOwnerRecommendations stops when the application context is cancelled.
// Stable daily keys deduplicate inserts across application instances.
func RunOwnerRecommendations(ctx context.Context, store *repository.OwnerDecisionRepository) {
	ticker := time.NewTicker(15 * time.Minute)
	defer ticker.Stop()
	for {
		if ctx.Err() != nil {
			return
		}
		ids, err := store.WorkspaceIDs(ctx)
		if err != nil {
			log.Printf("owner recommendation workspace scan: %v", err)
		}
		for _, ws := range ids {
			runCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			err := store.Refresh(runCtx, ws)
			cancel()
			if err != nil {
				log.Printf("owner recommendations workspace %d: %v", ws, err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
