package mail

import (
	"bytes"
	"io"
	"mime"
	"mime/multipart"
	netmail "net/mail"
	"strings"
	"testing"
	"time"
)

func TestBuildWithAttachment(t *testing.T) {
	pdf := bytes.Repeat([]byte("%PDF-1.4 data "), 100)
	raw, err := Build(Message{
		To: "ann@example.com", Subject: "Café catalog", Body: "Hello\nSee attached.",
		ReplyTo:     "owner@rivera.example",
		Attachments: []Attachment{{Name: "catalog.pdf", ContentType: "application/pdf", Data: pdf}},
	}, `"Rivera Coffee via AumKeeper" <no-reply@aumkeeper.com>`, time.Unix(0, 0))
	if err != nil {
		t.Fatal(err)
	}
	msg, err := netmail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if got := msg.Header.Get("Reply-To"); got != "owner@rivera.example" {
		t.Errorf("Reply-To = %q", got)
	}
	if subj, _ := new(mime.WordDecoder).DecodeHeader(msg.Header.Get("Subject")); subj != "Café catalog" {
		t.Errorf("Subject = %q", subj)
	}
	_, params, err := mime.ParseMediaType(msg.Header.Get("Content-Type"))
	if err != nil {
		t.Fatal(err)
	}
	mr := multipart.NewReader(msg.Body, params["boundary"])
	text, _ := mr.NextPart()
	if b, _ := io.ReadAll(text); !strings.Contains(string(b), "See attached.") {
		t.Errorf("body = %q", b)
	}
	att, err := mr.NextPart()
	if err != nil {
		t.Fatal(err)
	}
	if att.FileName() != "catalog.pdf" {
		t.Errorf("filename = %q", att.FileName())
	}
	// multipart.Reader decodes quoted-printable only; decode base64 by hand.
	enc, _ := io.ReadAll(att)
	if !strings.HasPrefix(string(enc), "JVBERi0xLjQ") {
		t.Errorf("attachment not base64 PDF: %.20s", enc)
	}
}

func TestBuildRejectsHeaderInjection(t *testing.T) {
	for _, m := range []Message{
		{To: "a@b.co\r\nBcc: x@y.co", Subject: "s"},
		{To: "a@b.co", Subject: "s\nBcc: x@y.co"},
		{To: "a@b.co", Subject: "s", ReplyTo: "r@b.co\nX: y"},
		{To: "a@b.co", Subject: "s", Attachments: []Attachment{{Name: "a\".pdf", ContentType: "application/pdf"}}},
	} {
		if _, err := Build(m, "a@b.co", time.Now()); err == nil {
			t.Errorf("want error for %+v", m)
		}
	}
}
