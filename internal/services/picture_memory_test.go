package services

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"testing"
)

func TestPictureMemory(t *testing.T) {
	encode := func(img image.Image, asJPEG bool) []byte {
		t.Helper()
		var b bytes.Buffer
		var err error
		if asJPEG {
			err = jpeg.Encode(&b, img, nil)
		} else {
			err = png.Encode(&b, img)
		}
		if err != nil {
			t.Fatal(err)
		}
		return b.Bytes()
	}
	small := image.Rect(0, 0, 8, 8)
	photo := encode(image.NewYCbCr(small, image.YCbCrSubsampleRatio420), true)
	progressive := bytes.Replace(photo, []byte{0xFF, 0xC0}, []byte{0xFF, 0xC2}, 1)
	deep := image.NewNRGBA64(small)
	deep.Set(1, 1, color.NRGBA64{R: 1, A: 2}) // stays 16-bit with transparency
	interlaced := encode(image.NewNRGBA(small), false)
	interlaced[28] = 1

	for _, x := range []struct {
		name string
		data []byte
		side int // the picture is taken to be side × side
		mb   int // before scaling
		ok   bool
	}{
		{"a phone photo", photo, 4000, 24, true},
		{"the largest photo", photo, 8000, 96, true},
		{"the largest progressive photo", progressive, 8000, 480, false},
		{"the largest PNG", encode(image.NewNRGBA(small), false), 8000, 256, true},
		{"the largest interlaced PNG", interlaced, 8000, 512, false},
		{"the largest 16-bit PNG", encode(deep, false), 8000, 512, false},
		{"not a whole JPEG", photo[:12], 8000, 1280, false},
	} {
		format, cfg := "jpeg", image.Config{ColorModel: color.YCbCrModel, Width: x.side, Height: x.side}
		if bytes.HasPrefix(x.data, []byte("\x89PNG")) {
			got, _ := png.DecodeConfig(bytes.NewReader(encode(deep, false)))
			format, cfg.ColorModel = "png", color.NRGBAModel
			if x.name == "the largest 16-bit PNG" {
				cfg.ColorModel = got.ColorModel
			}
		}
		need := pictureMemory(x.data, cfg, format, ProductThumbSide)
		if got := (need - 32*ProductThumbSide*x.side) / 1_000_000; got != x.mb {
			t.Errorf("%s: %d MB, want %d", x.name, got, x.mb)
		}
		if ok := need <= maxPictureMemory; ok != x.ok {
			t.Errorf("%s: allowed %v", x.name, ok)
		}
	}
}

// A picture that would take too much memory is refused with a way forward
// before it is decoded; an ordinary one of the largest size still works.
func TestPictureTooDetailed(t *testing.T) {
	if testing.Short() {
		t.Skip("encodes large pictures")
	}
	var b bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(&b, image.NewNRGBA64(image.Rect(0, 0, 7600, 7600))); err != nil {
		t.Fatal(err)
	}
	if _, err := CheckProductImage(b.Bytes()); !errors.Is(err, errPictureMemory) {
		t.Errorf("a picture that needs too much: %v", err)
	}
	if _, err := shrinkJPEG(b.Bytes(), 320); !errors.Is(err, errPictureMemory) {
		t.Errorf("reading it: %v", err)
	}
	b.Reset()
	if err := jpeg.Encode(&b, image.NewGray(image.Rect(0, 0, 8000, 6000)), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := CheckProductImage(b.Bytes()); err != nil {
		t.Errorf("a large photo: %v", err)
	}
	if _, err := shrinkJPEG(b.Bytes(), 320); err != nil {
		t.Errorf("shrinking it: %v", err)
	}
}
