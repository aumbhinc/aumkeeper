package main

import (
	"bytes"
	"context"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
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

// Staff profile photos can be added from the staff edit page and show on
// the staff list for owners and admins only. The return address after an
// upload is limited to the staff edit page; anything else goes to the
// performance page.
func TestStaffPhotosFromEditAndList(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_staff_photos")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	staffRepo := repository.NewStaffRepository(repos)
	staffSvc := services.NewStaffService(staffRepo)
	taskSvc := services.NewTaskService(repository.NewTaskRepository(repos))
	perf := services.NewPerformanceService(repository.NewPerformanceRepository(repos), staffRepo, taskSvc, time.UTC)
	r := render.NewRenderer(loadTemplates(t), false)

	owner := newAccount(t, ctx, pool, "photo-staff-owner@example.com")
	owner.Role = domain.RoleOwner
	member := owner
	member.Role = domain.RoleMember

	s, err := staffSvc.CreateStaff(ctx, domain.Staff{
		WorkspaceID: owner.Workspace.ID, FirstName: "Jane", LastName: "Doe", Role: "Cashier",
		Email: "jane-photo@example.com", PhoneNumber: "555-123-4567",
	})
	if err != nil {
		t.Fatal(err)
	}
	id := strconv.Itoa(s.ID)

	mux := func(acct domain.Account) http.Handler {
		m := http.NewServeMux()
		wrap := func(h http.Handler) http.Handler { return asAccount(acct, h) }
		m.Handle("/staffs", wrap(handlers.NewStaffsHandler(r, staffSvc).WithPhotos(perf)))
		handlers.NewPerformanceHandler(r, perf).Register(m, wrap)
		return m
	}
	upload := func(acct domain.Account, target string, pic []byte) *httptest.ResponseRecorder {
		t.Helper()
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		fw, _ := mw.CreateFormFile("image", "pic.png")
		fw.Write(pic)
		mw.Close()
		req := httptest.NewRequest(http.MethodPost, target, &body)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		rec := httptest.NewRecorder()
		mux(acct).ServeHTTP(rec, req)
		return rec
	}
	get := func(acct domain.Account, target string) string {
		t.Helper()
		rec := httptest.NewRecorder()
		mux(acct).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: %d", target, rec.Code)
		}
		return rec.Body.String()
	}

	photoURL := "/performance/staff/" + id + "/photo"
	editURL := "/staffs/" + id + "/edit"

	if loc := upload(owner, photoURL+"?next="+editURL, testPNG()).Header().Get("Location"); loc != editURL+"?photo=1" {
		t.Errorf("upload from edit page returned to %q", loc)
	}
	if loc := upload(owner, photoURL+"?next="+editURL, []byte("not a picture")).Header().Get("Location"); loc != editURL+"?err=photo-type" {
		t.Errorf("bad upload from edit page returned to %q", loc)
	}
	for _, next := range []string{"https://evil.example/", "//evil.example/", "/staffs/999/edit"} {
		loc := upload(owner, photoURL+"?next="+next, testPNG()).Header().Get("Location")
		if !strings.HasPrefix(loc, "/performance/staff/"+id+"?") {
			t.Errorf("next=%q was not refused: returned to %q", next, loc)
		}
	}

	if !strings.Contains(get(owner, "/staffs"), photoURL+"?v=") {
		t.Error("owner's staff list does not show the profile photo")
	}
	if strings.Contains(get(member, "/staffs"), photoURL+"?v=") {
		t.Error("a member's staff list shows profile photos")
	}
}
