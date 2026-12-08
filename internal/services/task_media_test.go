package services

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"

	"aumkeeper/internal/domain"
)

func TestCheckUpload(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 40, 30))
	img.Set(1, 1, color.RGBA{255, 0, 0, 255})
	var pic bytes.Buffer
	png.Encode(&pic, img)

	ok := map[string]struct {
		data []byte
		kind string
		ct   string
	}{
		"png photo":  {pic.Bytes(), domain.MediaPhoto, "image/png"},
		"mp4 video":  {append([]byte("\x00\x00\x00\x18ftypisom\x00\x00\x02\x00"), make([]byte, 64)...), domain.MediaVideo, "video/mp4"},
		"iPhone mov": {append([]byte("\x00\x00\x00\x14ftypqt  \x00\x00\x00\x00"), make([]byte, 64)...), domain.MediaVideo, "video/quicktime"},
		"webm video": {append([]byte("\x1A\x45\xDF\xA3\x9F\x42\x86\x81\x01\x42\xF7\x81\x01\x42\xF2\x81\x04\x42\xF3\x81\x08\x42\x82\x84webm"), make([]byte, 64)...), domain.MediaVideo, "video/webm"},
	}
	for name, c := range ok {
		got, err := CheckUpload(c.data)
		if err != nil || got.Kind != c.kind || got.ContentType != c.ct {
			t.Errorf("%s: %+v, %v", name, got.Kind+" "+got.ContentType, err)
		}
	}
	bad := map[string][]byte{
		"empty":      nil,
		"text":       []byte("hello, this is not a picture"),
		"svg":        []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`),
		"huge video": append([]byte("\x00\x00\x00\x18ftypisom"), make([]byte, MaxTaskVideoBytes)...),
	}
	for name, data := range bad {
		var me *MediaError
		if _, err := CheckUpload(data); !errors.As(err, &me) {
			t.Errorf("%s: want a MediaError, got %v", name, err)
		}
	}
}

func TestCheckLink(t *testing.T) {
	got, err := CheckLink("youtube.com/watch?v=abc", "")
	if err != nil || got.URL != "https://youtube.com/watch?v=abc" || got.Title != "youtube.com" || got.Kind != domain.MediaLink {
		t.Errorf("bare link: %+v %v", got, err)
	}
	got, err = CheckLink(" https://www.example.com/guide ", "  Closing   checklist ")
	if err != nil || got.Title != "Closing checklist" {
		t.Errorf("titled link: %+v %v", got, err)
	}
	for _, raw := range []string{"javascript:alert(1)", "ftp://example.com/x", "not a link", "https://localhost/x", "https://"} {
		if _, err := CheckLink(raw, ""); err == nil {
			t.Errorf("%q should be refused", raw)
		}
	}
	if _, err := CheckLink("https://example.com", strings.Repeat("a", 121)); err == nil {
		t.Error("long title should be refused")
	}
}
