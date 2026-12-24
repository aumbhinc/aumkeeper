package services

import (
	"bufio"
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	mailer "aumkeeper/internal/mail"
	"aumkeeper/internal/repository"
)

// inviteTeam keeps one invitation, as far as Invite needs.
type inviteTeam struct {
	repository.TeamRepository
	pending bool
}

func (f *inviteTeam) EmailHasWorkspace(context.Context, string) (bool, error) { return false, nil }
func (f *inviteTeam) CountPendingInvites(context.Context, int, time.Time) (int, error) {
	return 0, nil
}
func (f *inviteTeam) CreateInvite(_ context.Context, inv domain.Invitation, _ int, _ []byte) (domain.Invitation, error) {
	f.pending = true
	return inv, nil
}
func (f *inviteTeam) RevokeInvite(context.Context, int, int, string) error {
	f.pending = false
	return nil
}

// An invitation is taken back only when its email certainly didn't go out:
// otherwise the person gets a link that no longer works (#1519).
func TestInviteStaysWhenItsEmailMayHaveGone(t *testing.T) {
	for name, tc := range map[string]struct {
		afterData string // the server's answer to the message; "" hangs up
		want      error
		pending   bool
	}{
		"taken, then hangs up at QUIT": {"250 queued", nil, true},
		"hangs up without an answer":   {"", ErrInviteUnconfirmed, true},
		"refused":                      {"554 rejected", ErrMailUnavailable, false},
	} {
		t.Run(name, func(t *testing.T) {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()
			go func() {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				defer c.Close()
				say := func(s string) { c.Write([]byte(s + "\r\n")) }
				say("220 fake ESMTP")
				r := bufio.NewReader(c)
				for inData := false; ; {
					line, err := r.ReadString('\n')
					line = strings.TrimSpace(line)
					switch {
					case err != nil, line == "QUIT":
						return
					case inData && line != ".":
					case inData:
						if tc.afterData == "" {
							return
						}
						inData = false
						say(tc.afterData)
					case line == "DATA":
						inData = true
						say("354 go ahead")
					default:
						say("250 ok")
					}
				}
			}()

			team := &inviteTeam{}
			box := &mailer.SMTPMailer{Addr: ln.Addr().String(), Host: "127.0.0.1", From: "no-reply@aumkeeper.com"}
			svc := NewTeamService(team, NewOnboardingService(nil, box), box)
			owner := domain.Account{Role: domain.RoleOwner, Workspace: &domain.Workspace{ID: 1, Name: "Shop"}}
			err = svc.Invite(context.Background(), owner, "new@example.test", domain.RoleMember, "https://app.test/invite")
			if !errors.Is(err, tc.want) {
				t.Errorf("err = %v, want %v", err, tc.want)
			}
			if team.pending != tc.pending {
				t.Errorf("pending = %v, want %v", team.pending, tc.pending)
			}
		})
	}
}
