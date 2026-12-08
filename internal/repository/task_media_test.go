package repository

import (
	"context"
	"errors"
	"os"
	"testing"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestTaskMedia(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.Exec(ctx, "TRUNCATE task_media, tasks, users, workspaces RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}
	ws := newWorkspace(t, ctx, pool, "a@example.com")
	other := newWorkspace(t, ctx, pool, "b@example.com")
	tasks := NewTaskRepository(New(pool))
	task, err := tasks.Create(ctx, domain.Task{WorkspaceID: ws.ID, Title: "Stack the shelf", Priority: "medium", Status: domain.TaskTodo, Kind: domain.TaskKindWork})
	if err != nil {
		t.Fatal(err)
	}
	media := NewTaskMediaRepository(New(pool))

	photo, err := media.AddMedia(ctx, domain.TaskMedia{WorkspaceID: ws.ID, TaskID: task.ID, Kind: domain.MediaPhoto, ContentType: "image/png"}, []byte("png-bytes"))
	if err != nil || photo.ID == 0 || photo.Size != 9 {
		t.Fatalf("add photo: %+v %v", photo, err)
	}
	if _, err := media.AddMedia(ctx, domain.TaskMedia{WorkspaceID: ws.ID, TaskID: task.ID, Kind: domain.MediaLink, Title: "Guide", URL: "https://example.com"}, nil); err != nil {
		t.Fatalf("add link: %v", err)
	}
	// Another workspace can't attach to, list or read this task's media.
	if _, err := media.AddMedia(ctx, domain.TaskMedia{WorkspaceID: other.ID, TaskID: task.ID, Kind: domain.MediaLink, URL: "https://x.com"}, nil); !errors.Is(err, ErrNotFound) {
		t.Errorf("cross-workspace add: %v", err)
	}
	if _, _, err := media.MediaFile(ctx, other.ID, task.ID, photo.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("cross-workspace read: %v", err)
	}

	list, err := media.MediaFor(ctx, ws.ID, []int{task.ID, 999})
	if err != nil || len(list[task.ID]) != 2 || list[task.ID][0].Kind != domain.MediaPhoto || list[task.ID][1].Title != "Guide" {
		t.Fatalf("list: %+v %v", list, err)
	}
	if n, _ := media.CountMedia(ctx, ws.ID, task.ID); n != 2 {
		t.Errorf("count %d", n)
	}
	m, data, err := media.MediaFile(ctx, ws.ID, task.ID, photo.ID)
	if err != nil || string(data) != "png-bytes" || m.ContentType != "image/png" {
		t.Errorf("file: %+v %q %v", m, data, err)
	}
	if err := media.DeleteMedia(ctx, ws.ID, task.ID, photo.ID); err != nil {
		t.Fatal(err)
	}
	if err := media.DeleteMedia(ctx, ws.ID, task.ID, photo.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("second delete: %v", err)
	}
	// Deleting the task removes its media.
	if err := tasks.Delete(ctx, ws.ID, task.ID); err != nil {
		t.Fatal(err)
	}
	if n, _ := media.CountMedia(ctx, ws.ID, task.ID); n != 0 {
		t.Errorf("media left after the task was deleted: %d", n)
	}
}
