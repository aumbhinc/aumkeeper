package mail

import (
	"bufio"
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"
)

// Failure drill (#190): the mail server is down or misbehaving. Every send
// must fail within its deadline and must not leave the connection open.

// fakeSMTP listens locally and hands each connection to serve.
func fakeSMTP(t *testing.T, serve func(net.Conn)) (addr string, closed chan struct{}) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	closed = make(chan struct{}, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		serve(conn)
		conn.Close()
		closed <- struct{}{}
	}()
	return ln.Addr().String(), closed
}

func testMailer(addr string) *SMTPMailer {
	return &SMTPMailer{Addr: addr, Host: "127.0.0.1", From: "AumKeeper <no-reply@aumkeeper.com>"}
}

var testMsg = Message{To: "ann@example.com", Subject: "Sign in", Body: "link"}

// waitClosed reports whether the server saw the client hang up.
func waitClosed(t *testing.T, closed chan struct{}) {
	t.Helper()
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("client left the SMTP connection open after the send failed")
	}
}

// drain reads until the client closes the connection.
func drain(c net.Conn) {
	buf := make([]byte, 512)
	for {
		if _, err := c.Read(buf); err != nil {
			return
		}
	}
}

func TestSMTPServerAcceptsButNeverGreets(t *testing.T) {
	addr, closed := fakeSMTP(t, drain)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()

	start := time.Now()
	err := testMailer(addr).Send(ctx, testMsg)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want deadline exceeded", err)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("send took %v after a 300ms deadline", took)
	}
	waitClosed(t, closed)
}

func TestSMTPServerStallsMidConversation(t *testing.T) {
	addr, closed := fakeSMTP(t, func(c net.Conn) {
		r := bufio.NewReader(c)
		c.Write([]byte("220 fake ESMTP\r\n"))
		r.ReadString('\n') // EHLO, never answered
		drain(c)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if err := testMailer(addr).Send(ctx, testMsg); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want deadline exceeded", err)
	}
	waitClosed(t, closed)
}

func TestSMTPCancelUnblocksSend(t *testing.T) {
	addr, closed := fakeSMTP(t, drain)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	if err := testMailer(addr).Send(ctx, testMsg); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want canceled", err)
	}
	waitClosed(t, closed)
}

func TestSMTPServerDown(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close() // nothing listens: connection refused

	start := time.Now()
	err = testMailer(addr).Send(context.Background(), testMsg)
	if err == nil || !strings.Contains(err.Error(), "smtp dial") {
		t.Fatalf("err = %v, want a dial error", err)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("refused connection took %v", took)
	}
}

func TestSMTPServerRejectsRecipient(t *testing.T) {
	addr, closed := fakeSMTP(t, func(c net.Conn) {
		r := bufio.NewReader(c)
		c.Write([]byte("220 fake ESMTP\r\n"))
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			switch cmd := strings.ToUpper(strings.SplitN(strings.TrimSpace(line), " ", 2)[0]); cmd {
			case "EHLO":
				c.Write([]byte("250 fake\r\n"))
			case "MAIL":
				c.Write([]byte("250 ok\r\n"))
			case "RCPT":
				c.Write([]byte("550 mailbox unavailable\r\n"))
			case "QUIT":
				c.Write([]byte("221 bye\r\n"))
				return
			default:
				c.Write([]byte("250 ok\r\n"))
			}
		}
	})
	err := testMailer(addr).Send(context.Background(), testMsg)
	if err == nil || !strings.Contains(err.Error(), "550") {
		t.Fatalf("err = %v, want the 550 rejection", err)
	}
	waitClosed(t, closed)
}

// The healthy path still delivers the whole message.
func TestSMTPDelivers(t *testing.T) {
	got := make(chan string, 1)
	addr, closed := fakeSMTP(t, func(c net.Conn) {
		r := bufio.NewReader(c)
		c.Write([]byte("220 fake ESMTP\r\n"))
		var data strings.Builder
		inData := false
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			if inData {
				if line == ".\r\n" {
					inData = false
					got <- data.String()
					c.Write([]byte("250 queued\r\n"))
					continue
				}
				data.WriteString(line)
				continue
			}
			switch strings.ToUpper(strings.SplitN(strings.TrimSpace(line), " ", 2)[0]) {
			case "DATA":
				inData = true
				c.Write([]byte("354 go ahead\r\n"))
			case "QUIT":
				c.Write([]byte("221 bye\r\n"))
				return
			default:
				c.Write([]byte("250 ok\r\n"))
			}
		}
	})
	if err := testMailer(addr).Send(context.Background(), testMsg); err != nil {
		t.Fatal(err)
	}
	select {
	case body := <-got:
		if !strings.Contains(body, "To: ann@example.com") || !strings.Contains(body, "Subject: Sign in") {
			t.Fatalf("delivered message missing headers:\n%s", body)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("message never delivered")
	}
	waitClosed(t, closed)
}
