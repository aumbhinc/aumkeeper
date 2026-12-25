package services

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"slices"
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
		{"not a whole JPEG", photo[:12], 8000, 1536, false},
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
// before it is decoded; an ordinary one still works.
func TestPictureTooDetailed(t *testing.T) {
	was := maxPictureMemory
	maxPictureMemory = 3_500_000
	defer func() { maxPictureMemory = was }()
	bounds := image.Rect(0, 0, 300, 300)
	var b bytes.Buffer
	if err := jpeg.Encode(&b, image.NewYCbCr(bounds, image.YCbCrSubsampleRatio420), nil); err != nil {
		t.Fatal(err)
	}
	photo := bytes.Clone(b.Bytes())
	b.Reset()
	if err := png.Encode(&b, image.NewGray16(bounds)); err != nil {
		t.Fatal(err)
	}
	gray := b.Bytes()
	after := func(extra ...byte) []byte { return slices.Concat(photo[:2], extra, photo[2:]) }
	// What follows a restart marker looks like a segment holding a smaller
	// size; the decoder doesn't take it for one.
	hidden := after(0xFF, 0xD0)
	adobe := append([]byte{0xFF, 0xEE, 0, 14}, "Adobe\x00d\x00\x00\x00\x00\x00"...)
	for _, x := range []struct {
		name string
		data []byte
		ok   bool
	}{
		{"a photo", photo, true},
		{"16-bit gray, perhaps with transparency", gray, false},
		{"a marker without a length", hidden, false},
		{"colors that need converting", after(adobe...), true}, // 5.5 bytes a pixel fit
	} {
		_, checked := CheckProductImage(x.data)
		_, read := shrinkJPEG(x.data, ProductThumbSide)
		if ok := checked == nil; ok != x.ok || !ok && !errors.Is(checked, errPictureMemory) {
			t.Errorf("%s: check: %v", x.name, checked)
		}
		if ok := read == nil; ok != x.ok || !ok && !errors.Is(read, errPictureMemory) {
			t.Errorf("%s: read: %v", x.name, read)
		}
	}
	if per := jpegBytesPerPixel(photo); per != 1.5 {
		t.Errorf("a photo stores %v bytes a pixel", per)
	}
	cfg := image.Config{ColorModel: color.YCbCrModel, Width: 100, Height: 100}
	if a, b := pictureMemory(photo, cfg, "jpeg", 10), pictureMemory(after(adobe...), cfg, "jpeg", 10); b-a != 40_000 {
		t.Errorf("converting colors counts %d bytes", b-a)
	}
	four := slices.Clone(photo) // four components, as in print files
	n := bytes.Index(four, []byte{0xFF, 0xC0})
	four[n+9] = 4
	four = slices.Insert(four, n+19, 4, 0x11, 0)
	if per := jpegBytesPerPixel(four); per != 1.75+4 {
		t.Errorf("four components store %v bytes a pixel", per)
	}
}
