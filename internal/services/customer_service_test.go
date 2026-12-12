package services

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

type fakeCustomerRepo struct {
	created []domain.Customer
	err     error
	photo   []byte
}

func (f *fakeCustomerRepo) Create(_ context.Context, c domain.Customer) (domain.Customer, error) {
	if f.err != nil {
		return domain.Customer{}, f.err
	}
	c.ID = len(f.created) + 1
	f.created = append(f.created, c)
	return c, nil
}

func (f *fakeCustomerRepo) List(context.Context, int) ([]domain.Customer, error) {
	return f.created, nil
}

func (f *fakeCustomerRepo) Get(_ context.Context, ws, id int) (domain.Customer, error) {
	for _, c := range f.created {
		if c.ID == id && c.WorkspaceID == ws {
			return c, nil
		}
	}
	return domain.Customer{}, repository.ErrNotFound
}

func (f *fakeCustomerRepo) Update(_ context.Context, c domain.Customer) (domain.Customer, error) {
	if f.err != nil {
		return domain.Customer{}, f.err
	}
	for i, old := range f.created {
		if old.ID == c.ID && old.WorkspaceID == c.WorkspaceID {
			f.created[i] = c
			return c, nil
		}
	}
	return domain.Customer{}, repository.ErrNotFound
}

func (f *fakeCustomerRepo) Delete(context.Context, int, int) error { return f.err }

func (f *fakeCustomerRepo) Activity(context.Context, int, int) (map[int]domain.CustomerActivity, error) {
	return nil, nil
}

func (f *fakeCustomerRepo) SetPhoto(_ context.Context, _, _ int, data []byte) (time.Time, error) {
	f.photo = data
	return time.Now(), f.err
}

func (f *fakeCustomerRepo) Photo(context.Context, int, int) ([]byte, time.Time, error) {
	if f.photo == nil {
		return nil, time.Time{}, repository.ErrNotFound
	}
	return f.photo, time.Now(), nil
}

func (f *fakeCustomerRepo) PhotoVersions(context.Context, int) (map[int]time.Time, error) {
	return nil, nil
}

func TestCreateCustomerValidation(t *testing.T) {
	cases := map[string]struct {
		c     domain.Customer
		field string
	}{
		"no name or company": {domain.Customer{WorkspaceID: 1, Email: "a@b.co"}, "firstName"},
		"blank name":         {domain.Customer{WorkspaceID: 1, FirstName: "  ", LastName: " "}, "firstName"},
		"first name only":    {domain.Customer{WorkspaceID: 1, FirstName: "Ann"}, "lastName"},
		"last name only":     {domain.Customer{WorkspaceID: 1, LastName: "Lee", Company: "Acme"}, "firstName"},
		"bad email":          {domain.Customer{WorkspaceID: 1, Company: "Acme", Email: "acme.com"}, "email"},
		"email with name":    {domain.Customer{WorkspaceID: 1, Company: "Acme", Email: "Bob <bob@acme.com>"}, "email"},
		"short phone":        {domain.Customer{WorkspaceID: 1, Company: "Acme", PhoneNumber: "555-0100"}, "phoneNumber"},
		"unknown state":      {domain.Customer{WorkspaceID: 1, Company: "Acme", State: "Texass"}, "state"},
		"bad zip":            {domain.Customer{WorkspaceID: 1, Company: "Acme", ZipCode: "7870"}, "zipCode"},
		"bad status":         {domain.Customer{WorkspaceID: 1, Company: "Acme", Status: "gone"}, "status"},
		"long company":       {domain.Customer{WorkspaceID: 1, Company: strings.Repeat("a", 201)}, "company"},
		"long notes":         {domain.Customer{WorkspaceID: 1, Company: "Acme", Notes: strings.Repeat("a", 2001)}, "notes"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			repo := &fakeCustomerRepo{}
			_, err := NewCustomerService(repo).CreateCustomer(context.Background(), tc.c)
			var ce CustomerErrors
			if !errors.As(err, &ce) || ce[tc.field] == "" {
				t.Fatalf("want error on %q, got %v", tc.field, err)
			}
			if len(repo.created) != 0 {
				t.Fatal("invalid customer must not be saved")
			}
		})
	}

	if _, err := NewCustomerService(&fakeCustomerRepo{}).CreateCustomer(context.Background(), domain.Customer{Company: "Acme"}); !errors.Is(err, ErrNoWorkspace) {
		t.Fatalf("want ErrNoWorkspace, got %v", err)
	}
}

func TestCreateCustomerNormalizes(t *testing.T) {
	repo := &fakeCustomerRepo{}
	got, err := NewCustomerService(repo).CreateCustomer(context.Background(), domain.Customer{
		WorkspaceID: 1, FirstName: " Ann ", LastName: "Lee ", Email: " Ann@Example.COM ",
		PhoneNumber: "(555) 123 4567", City: "  New   York ",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.FirstName != "Ann" || got.LastName != "Lee" || got.Email != "ann@example.com" || got.Status != "active" ||
		got.PhoneNumber != "555-123-4567" || got.City != "New York" {
		t.Fatalf("not normalized: %+v", got)
	}

	// A company with no person's name and no email is fine.
	if _, err := NewCustomerService(repo).CreateCustomer(context.Background(), domain.Customer{WorkspaceID: 1, Company: "Acme"}); err != nil {
		t.Fatal(err)
	}
}

func TestCreateCustomerDuplicateEmail(t *testing.T) {
	repo := &fakeCustomerRepo{err: repository.ErrDuplicate}
	_, err := NewCustomerService(repo).CreateCustomer(context.Background(), domain.Customer{WorkspaceID: 1, Company: "Acme", Email: "a@acme.com"})
	var ce CustomerErrors
	if !errors.As(err, &ce) || ce["email"] == "" {
		t.Fatalf("want email error, got %v", err)
	}
}

func TestCustomerName(t *testing.T) {
	if got := CustomerName(domain.Customer{FirstName: "Ann", LastName: "Lee", Company: "Acme"}); got != "Ann Lee" {
		t.Errorf("got %q", got)
	}
	if got := CustomerName(domain.Customer{Company: "Acme"}); got != "Acme" {
		t.Errorf("got %q", got)
	}
}

func TestCustomerErrorsShowEveryProblem(t *testing.T) {
	_, err := NewCustomerService(&fakeCustomerRepo{}).CreateCustomer(context.Background(), domain.Customer{
		WorkspaceID: 1, Email: "nope", PhoneNumber: "12", ZipCode: "abc", State: "Nowhere",
	})
	var ce CustomerErrors
	if !errors.As(err, &ce) {
		t.Fatalf("want CustomerErrors, got %v", err)
	}
	for _, f := range []string{"firstName", "email", "phoneNumber", "zipCode", "state"} {
		if ce[f] == "" {
			t.Errorf("no error for %s: %v", f, ce)
		}
	}
	if ce.Error() != ce["firstName"] {
		t.Errorf("Error() should report the first field on the form, got %q", ce.Error())
	}
}

func TestUpdateAndDeleteCustomer(t *testing.T) {
	repo := &fakeCustomerRepo{}
	svc := NewCustomerService(repo)
	ctx := context.Background()
	c, err := svc.CreateCustomer(ctx, domain.Customer{WorkspaceID: 1, Company: "Acme"})
	if err != nil {
		t.Fatal(err)
	}

	c.Company, c.Status = "Acme Corp", domain.CustomerInactive
	got, err := svc.UpdateCustomer(ctx, c)
	if err != nil || got.Company != "Acme Corp" || got.Status != "inactive" {
		t.Fatalf("update: %+v %v", got, err)
	}
	if _, err := svc.UpdateCustomer(ctx, domain.Customer{WorkspaceID: 1, ID: 99, Company: "X"}); !errors.Is(err, ErrCustomerNotFound) {
		t.Fatalf("update missing: want ErrCustomerNotFound, got %v", err)
	}
	if _, err := svc.GetCustomer(ctx, 2, c.ID); !errors.Is(err, ErrCustomerNotFound) {
		t.Fatalf("other workspace: want ErrCustomerNotFound, got %v", err)
	}

	repo.err = repository.ErrHasOrders
	if err := svc.DeleteCustomer(ctx, 1, c.ID); !errors.Is(err, ErrCustomerHasOrders) {
		t.Fatalf("delete with orders: got %v", err)
	}
	repo.err = repository.ErrNotFound
	if err := svc.DeleteCustomer(ctx, 1, c.ID); !errors.Is(err, ErrCustomerNotFound) {
		t.Fatalf("delete missing: got %v", err)
	}
}

func TestSetCustomerPhotoChecksAndShrinks(t *testing.T) {
	svc := NewCustomerService(&fakeCustomerRepo{})
	ctx := context.Background()

	if err := svc.SetCustomerPhoto(ctx, 1, 1, []byte("not a picture")); err == nil {
		t.Fatal("a non-image was accepted")
	}

	var buf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 1200, 900))
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	repo := &fakeCustomerRepo{}
	svc = NewCustomerService(repo)
	if err := svc.SetCustomerPhoto(ctx, 1, 1, buf.Bytes()); err != nil {
		t.Fatalf("valid PNG rejected: %v", err)
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(repo.photo))
	if err != nil {
		t.Fatalf("stored photo unreadable: %v", err)
	}
	if cfg.Width > CustomerPhotoSide || cfg.Height > CustomerPhotoSide {
		t.Fatalf("photo not shrunk: %dx%d", cfg.Width, cfg.Height)
	}
}
