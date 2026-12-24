package services

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"runtime/debug"
)

// maxPictureMemory is the most memory reading one picture may take; the
// machine has 1 GB for everything. A variable only for tests.
var maxPictureMemory = 512 << 20

// pictureTurn lets one picture be read at a time, so that several uploads
// together need no more memory than one.
var pictureTurn = make(chan struct{}, 1)

// withPicture decodes data and runs use on it, in turn. longest is the length
// its longest edge is about to be scaled to.
func withPicture(data []byte, longest int, use func(image.Image) error) error {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return err
	}
	need := pictureMemory(data, cfg, format, longest)
	if need > maxPictureMemory {
		return errPictureMemory
	}
	pictureTurn <- struct{}{}
	defer func() { <-pictureTurn }()
	if need > 64<<20 {
		defer debug.FreeOSMemory() // before the next picture needs as much
	}
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return err
	}
	return use(src)
}

var errPictureMemory = &ImageError{"This picture is too detailed to use. Save it as an ordinary JPEG and try again."}

// pictureMemory estimates what decoding a picture and scaling it takes.
func pictureMemory(data []byte, cfg image.Config, format string, longest int) int {
	pixels := cfg.Width * cfg.Height
	var decoded int
	switch {
	case format == "jpeg":
		decoded = int(jpegBytesPerPixel(data) * float64(pixels))
		if cfg.ColorModel == color.RGBAModel || adobeJPEG(data) {
			decoded += 4 * pixels // its colors are converted into a second picture
		}
	case cfg.ColorModel == color.RGBA64Model || cfg.ColorModel == color.NRGBA64Model || cfg.ColorModel == color.Gray16Model:
		decoded = 8 * pixels // gray too: with transparency it is decoded in color
	case format == "webp":
		decoded = 8 * pixels // the transparency is decoded as a picture of its own
	default:
		decoded = 4 * pixels
	}
	if format == "png" && len(data) > 28 && data[28] != 0 {
		decoded *= 2 // interlaced: each pass is a picture of its own
	}
	// The scaler keeps four float64s for every new column and old row.
	width := cfg.Width
	if edge := max(cfg.Width, cfg.Height); edge > longest {
		width = max(1, cfg.Width*longest/edge)
	}
	return decoded + 32*width*cfg.Height
}

// adobeJPEG reports an Adobe segment, which can say that the colors need
// converting. It may come after the size, where DecodeConfig doesn't look.
func adobeJPEG(b []byte) bool {
	for {
		i := bytes.Index(b, []byte("Adobe"))
		if i < 0 {
			return false
		}
		if i >= 4 && b[i-4] == 0xFF && b[i-3] == 0xEE {
			return true
		}
		b = b[i+5:]
	}
}

// jpegBytesPerPixel reads how much a JPEG stores for each pixel. A
// progressive one also keeps four bytes for every sample until the end.
// Anything this doesn't read exactly as the decoder does counts as the most.
func jpegBytesPerPixel(b []byte) float64 {
	const most = 24 // four components, progressive, and their conversion
	for i := 2; i+9 < len(b) && b[i] == 0xFF; {
		marker := b[i+1]
		if marker == 0xFF { // padding
			i++
			continue
		}
		if marker < 0xC0 || marker >= 0xD0 && marker <= 0xDA {
			return most // no length follows, or the picture began without a size
		}
		if marker <= 0xC2 {
			parts := int(b[i+9])
			if i+10+3*parts > len(b) {
				return most
			}
			sum, h, v := 0, 1, 1
			for c := range parts {
				f := b[i+11+3*c]
				ch, cv := int(f>>4), int(f&15)
				sum, h, v = sum+ch*cv, max(h, ch), max(v, cv)
			}
			if parts == 1 {
				sum, h, v = 1, 1, 1
			}
			per := float64(sum) / float64(max(1, h*v))
			if marker == 0xC2 {
				per *= 5
			}
			if parts == 4 {
				per += 4 // converted into a second picture
			}
			return min(per, most)
		}
		i += 2 + int(binary.BigEndian.Uint16(b[i+2:]))
	}
	return most
}
