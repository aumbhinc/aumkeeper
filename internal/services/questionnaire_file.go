package services

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/jpeg"
	"net/http"

	"golang.org/x/image/draw"
)

// Limits for a photo or menu sent on an owner questionnaire (#1570).
const (
	MaxQuestionnaireUpload = 15 << 20 // a phone photo as taken
	maxQuestionnaireStored = 5 << 20
	questionnaireSide      = 2400       // pixels: a menu's small print stays readable
	maxQuestionnairePixels = 50_000_000 // what is decoded at once
)

// questionnaireDecodes bounds memory: a large photo takes about 200 MB while
// it is being made smaller.
var questionnaireDecodes = make(chan struct{}, 2)

// PrepareQuestionnaireFile checks an upload by its contents and returns what
// is stored: a new JPEG, upright and without the camera's details (such as
// where the photo was taken), or a PDF as it is when pdf is allowed.
func PrepareQuestionnaireFile(data []byte, pdf bool) (out []byte, contentType string, err error) {
	if len(data) == 0 {
		return nil, "", &ImageError{"Choose a photo first."}
	}
	if len(data) > MaxQuestionnaireUpload {
		return nil, "", &ImageError{"Photos can be up to 15 MB. Choose a smaller one."}
	}
	kind := http.DetectContentType(data)
	if kind == "application/pdf" && pdf {
		if len(data) > maxQuestionnaireStored {
			return nil, "", &ImageError{"A PDF can be up to 5 MB. Send photos of the pages instead."}
		}
		return data, kind, nil
	}
	format, ok := allowedImageTypes[kind]
	if !ok {
		if pdf {
			return nil, "", &ImageError{"Choose a photo (JPEG, PNG or WebP) or a PDF."}
		}
		return nil, "", &ImageError{"Choose a photo (JPEG, PNG or WebP)."}
	}
	cfg, got, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || got != format || cfg.Width <= 0 || cfg.Height <= 0 {
		return nil, "", &ImageError{"This photo could not be read. Try taking it again."}
	}
	if cfg.Width > 12000 || cfg.Height > 12000 || cfg.Width*cfg.Height > maxQuestionnairePixels {
		return nil, "", &ImageError{"This photo is too large. Take it again at a smaller size."}
	}
	questionnaireDecodes <- struct{}{}
	defer func() { <-questionnaireDecodes }()
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, "", &ImageError{"This photo could not be read. Try taking it again."}
	}
	b := src.Bounds()
	scale := min(1, float64(questionnaireSide)/float64(max(b.Dx(), b.Dy())))
	dst := image.NewRGBA(image.Rect(0, 0, max(1, int(float64(b.Dx())*scale)), max(1, int(float64(b.Dy())*scale))))
	draw.Draw(dst, dst.Bounds(), image.White, image.Point{}, draw.Src)
	draw.CatmullRom.Scale(dst, dst.Bounds(), src, b, draw.Over, nil)
	if format == "jpeg" {
		dst = upright(dst, jpegOrientation(data))
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: 85}); err != nil {
		return nil, "", err
	}
	if buf.Len() > maxQuestionnaireStored {
		return nil, "", errors.New("questionnaire photo larger than its limit after shrinking")
	}
	return buf.Bytes(), "image/jpeg", nil
}

// jpegOrientation reads the EXIF orientation (1 to 8), 1 when there is none.
func jpegOrientation(b []byte) int {
	for i := 2; i+4 <= len(b) && b[i] == 0xFF; {
		marker, size := b[i+1], int(binary.BigEndian.Uint16(b[i+2:]))
		if marker == 0xDA || size < 2 || i+2+size > len(b) {
			return 1
		}
		seg := b[i+4 : i+2+size]
		if marker == 0xE1 && bytes.HasPrefix(seg, []byte("Exif\x00\x00")) {
			return tiffOrientation(seg[6:])
		}
		i += 2 + size
	}
	return 1
}

func tiffOrientation(t []byte) int {
	if len(t) < 8 {
		return 1
	}
	var o binary.ByteOrder = binary.BigEndian
	if t[0] == 'I' {
		o = binary.LittleEndian
	}
	at := uint64(o.Uint32(t[4:]))
	if at+2 > uint64(len(t)) {
		return 1
	}
	for n, e := uint64(o.Uint16(t[at:])), at+2; n > 0 && e+12 <= uint64(len(t)); n, e = n-1, e+12 {
		if o.Uint16(t[e:]) == 0x0112 {
			if v := int(o.Uint16(t[e+8:])); v >= 1 && v <= 8 {
				return v
			}
			return 1
		}
	}
	return 1
}

// upright turns a picture by its EXIF orientation.
func upright(src *image.RGBA, orientation int) *image.RGBA {
	if orientation < 2 || orientation > 8 {
		return src
	}
	w, h := src.Rect.Dx(), src.Rect.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	if orientation >= 5 {
		dst = image.NewRGBA(image.Rect(0, 0, h, w))
	}
	for y := range h {
		for x := range w {
			var dx, dy int
			switch orientation {
			case 2:
				dx, dy = w-1-x, y
			case 3:
				dx, dy = w-1-x, h-1-y
			case 4:
				dx, dy = x, h-1-y
			case 5:
				dx, dy = y, x
			case 6:
				dx, dy = h-1-y, x
			case 7:
				dx, dy = h-1-y, w-1-x
			case 8:
				dx, dy = y, w-1-x
			}
			copy(dst.Pix[dst.PixOffset(dx, dy):][:4], src.Pix[src.PixOffset(x, y):][:4])
		}
	}
	return dst
}
