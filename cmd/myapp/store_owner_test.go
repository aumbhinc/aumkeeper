package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"aumkeeper/api/handlers"
	"aumkeeper/internal/domain"
)

type fakeAccounts struct {
	acct domain.Account
	err  error
}

func (f fakeAccounts) Account(context.Context, string) (domain.Account, error) { return f.acct, f.err }

func TestStoreOwnerCheckOnlyTheStoresOwner(t *testing.T) {
	ws := &domain.Workspace{ID: 7}
	other := &domain.Workspace{ID: 8}
	cases := []struct {
		name   string
		cookie bool
		acct   domain.Account
		err    error
		want   bool
	}{
		{"owner of this store", true, domain.Account{Workspace: ws, Role: domain.RoleOwner}, nil, true},
		{"no session cookie", false, domain.Account{Workspace: ws, Role: domain.RoleOwner}, nil, false},
		{"admin", true, domain.Account{Workspace: ws, Role: domain.RoleAdmin}, nil, false},
		{"member", true, domain.Account{Workspace: ws, Role: domain.RoleMember}, nil, false},
		{"owner of another business", true, domain.Account{Workspace: other, Role: domain.RoleOwner}, nil, false},
		{"no business", true, domain.Account{Role: domain.RoleOwner}, nil, false},
		{"second factor pending", true, domain.Account{Workspace: ws, Role: domain.RoleOwner, SecondFactorPending: true}, nil, false},
		{"store PIN session", true, domain.Account{Workspace: ws, Role: domain.RoleOwner, StoreStaffID: 3}, nil, false},
		{"lookup error", true, domain.Account{Workspace: ws, Role: domain.RoleOwner}, errors.New("db down"), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/shop/demo", nil)
			if c.cookie {
				r.AddCookie(&http.Cookie{Name: handlers.SessionCookie, Value: "token"})
			}
			if got := storeOwnerCheck(fakeAccounts{c.acct, c.err})(r, ws.ID); got != c.want {
				t.Fatalf("got %v, want %v", got, c.want)
			}
		})
	}
	if storeOwnerCheck(nil)(httptest.NewRequest(http.MethodGet, "/", nil), 7) {
		t.Fatal("no account service must mean no link")
	}
}
