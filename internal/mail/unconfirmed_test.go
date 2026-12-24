package mail

import (
	"bufio"
	"context"
	"errors"
	"net"
	"net/textproto"
	"strings"
	"testing"
	"time"
)

// What a send reports depends on how far it got (#1514): once the server may
// have the message, it must not look like one that is safe to send again.
func TestSendAfterTheMessageWasHandedOver(t *testing.T) {
	serve := func(afterData, onQuit func(net.Conn) bool) func(net.Conn) {
		return func(c net.Conn) {
			r := bufio.NewReader(c)
			c.Write([]byte("220 fake ESMTP\r\n"))
			for inData := false; ; {
				line, err := r.ReadString('\n')
				if err != nil {
					return
				}
				if inData {
					if line == ".\r\n" {
						inData = false
						if !afterData(c) {
							return
						}
					}
					continue
				}
				switch strings.ToUpper(strings.SplitN(strings.TrimSpace(line), " ", 2)[0]) {
				case "DATA":
					inData = true
					c.Write([]byte("354 go ahead\r\n"))
				case "QUIT":
					if !onQuit(c) {
						return
					}
				default:
					c.Write([]byte("250 ok\r\n"))
				}
			}
		}
	}
	say := func(s string) func(net.Conn) bool {
		return func(c net.Conn) bool { c.Write([]byte(s + "\r\n")); return true }
	}
	hangUp := func(net.Conn) bool { return false }
	silent := func(c net.Conn) bool { drain(c); return false }

	for name, tc := range map[string]struct {
		afterData, onQuit func(net.Conn) bool
		ok, unconfirmed   bool
	}{
		"confirmed, then hangs up at QUIT": {say("250 queued"), hangUp, true, false},
		"never answers":                    {silent, hangUp, false, true},
		"hangs up without an answer":       {hangUp, hangUp, false, true},
		"refuses the message":              {say("554 rejected"), say("221 bye"), false, false},
		"asks to try later":                {say("451 try later"), say("221 bye"), false, false},
	} {
		t.Run(name, func(t *testing.T) {
			addr, closed := fakeSMTP(t, serve(tc.afterData, tc.onQuit))
			ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
			defer cancel()
			err := testMailer(addr).Send(ctx, testMsg)
			if (err == nil) != tc.ok || errors.Is(err, ErrUnconfirmed) != tc.unconfirmed {
				t.Fatalf("err = %v; want sent %v, unconfirmed %v", err, tc.ok, tc.unconfirmed)
			}
			var reply *textproto.Error
			if !tc.ok && !tc.unconfirmed && !errors.As(err, &reply) {
				t.Errorf("the server's refusal is lost: %v", err)
			}
			if name == "never answers" && !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("the timeout is lost: %v", err)
			}
			waitClosed(t, closed)
		})
	}
}
