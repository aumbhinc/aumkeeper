package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

func TestMaintenancePortal(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := t.Context()
	pool := isolatedPool(t, ctx, dsn, "maintenance_portal")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	svc := services.NewTaskService(repository.NewTaskRepository(repos)).WithMedia(repository.NewTaskMediaRepository(repos))
	h := handlers.NewTasksHandler(render.NewRenderer(loadTemplates(t), false), svc, nil, time.UTC)
	owner := newAccount(t, ctx, pool, "orders@example.com")
	other := newAccount(t, ctx, pool, "other@example.com")
	owner.Role, other.Role = domain.RoleOwner, domain.RoleOwner
	ws := owner.Workspace.ID
	request := func(a domain.Account, path string, form url.Values, status int) string {
		t.Helper()
		method := "GET"
		if form != nil {
			method = "POST"
		}
		req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		asAccount(a, h).ServeHTTP(rec, req)
		if rec.Code != status {
			t.Fatalf("%s returned %d, want %d: %.200s", path, rec.Code, status, rec.Body.String())
		}
		if status == http.StatusSeeOther && !strings.HasPrefix(rec.Header().Get("Location"), "/tasks?msg=task_added&view=maintenance") {
			t.Fatal(rec.Header())
		}
		return rec.Body.String()
	}
	const portal = "/tasks?view=maintenance"
	if !strings.Contains(request(owner, "/addtask?view=maintenance", nil, 200), `name="maintenance"`) {
		t.Fatal("missing maintenance form")
	}
	form := url.Values{"maintenance": {"1"}, "notes": {"Test site <unsafe>"}, "needsCheck": {"1"}, "priority": {"high"}}
	if !strings.Contains(request(owner, "/addtask", form, 422), `name="maintenance"`) {
		t.Fatal("lost maintenance mode after validation")
	}
	form.Set("title", "Broken dispenser")
	request(owner, "/addtask", form, 303)
	tasks, err := svc.ListTasks(ctx, ws, repository.TaskFilter{Kind: domain.TaskKindMaintenance})
	if err != nil || len(tasks) != 1 || !tasks[0].NeedsCheck {
		t.Fatalf("saved orders: %v %v", tasks, err)
	}
	id := tasks[0].ID
	normal, err := svc.CreateTask(ctx, domain.Task{WorkspaceID: ws, Title: "Other work"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.AddMedia(ctx, ws, id, owner.User.ID, []services.PreparedMedia{{Kind: domain.MediaPhoto, ContentType: "image/jpeg", Data: []byte("test")}}); err != nil {
		t.Fatal(err)
	}
	list := request(owner, portal, nil, 200)
	if !strings.Contains(list, "Broken dispenser") || strings.Contains(list, "Other work") {
		t.Fatal("incorrect maintenance list")
	}
	if strings.Contains(request(owner, portal+"&status=done", nil, 200), "Broken dispenser") {
		t.Fatal("open order in history")
	}
	order := portal + "&order=" + strconv.Itoa(id)
	page := request(owner, order, nil, 200)
	for _, want := range []string{"MAINTENANCE ORDER", "Test site &lt;unsafe&gt;", "/media/", "Broken dispenser"} {
		if !strings.Contains(page, want) {
			t.Errorf("order missing %s", want)
		}
	}
	request(other, order, nil, 404)
	request(owner, portal+"&order="+strconv.Itoa(normal.ID), nil, 404)
	request(owner, portal+"&order=bad", nil, 404)
}
