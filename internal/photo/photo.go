// Package photo cleans pictures people upload.
package photo

import (
	"bytes"
	"encoding/binary"
)

// WithoutLocation drops a photo's camera data, which can say where it was taken.
// Anything it doesn't understand is returned as it is.
func WithoutLocation(b []byte) []byte {
	const png = "\x89PNG\r\n\x1a\n"
	switch {
	case bytes.HasPrefix(b, []byte(png)):
		out := append(make([]byte, 0, len(b)), png...)
		for i := len(png); i+12 <= len(b); {
			end := i + 12 + int(binary.BigEndian.Uint32(b[i:]))
			if end > len(b) || end < i+12 {
				return b
			}
			switch string(b[i+4 : i+8]) {
			case "eXIf", "tEXt", "zTXt", "iTXt":
			default:
				out = append(out, b[i:end]...)
			}
			i = end
		}
		return out
	case len(b) > 12 && string(b[:4]) == "RIFF" && string(b[8:12]) == "WEBP":
		out := append(make([]byte, 0, len(b)), b[:12]...)
		for i := 12; i+8 <= len(b); {
			end := i + 8 + int(binary.LittleEndian.Uint32(b[i+4:]))
			end += (end - i) % 2 // chunks are padded to an even length
			if end > len(b) || end < i+8 {
				return b
			}
			if kind := string(b[i : i+4]); kind != "EXIF" && kind != "XMP " {
				at := len(out)
				if out = append(out, b[i:end]...); kind == "VP8X" && end > i+8 {
					out[at+8] &^= 0x0C // it no longer has either
				}
			}
			i = end
		}
		binary.LittleEndian.PutUint32(out[4:], uint32(len(out)-8))
		return out
	case !bytes.HasPrefix(b, []byte{0xFF, 0xD8}):
		return b
	}
	out := append(make([]byte, 0, len(b)), b[:2]...)
	for i := 2; i+4 <= len(b) && b[i] == 0xFF; {
		if b[i+1] == 0xDA { // the picture itself
			return append(out, b[i:]...)
		}
		end := i + 2 + int(b[i+2])<<8 + int(b[i+3])
		if end > len(b) || end < i+4 {
			break
		}
		if b[i+1] != 0xE1 && b[i+1] != 0xED { // Exif and XMP, IPTC
			out = append(out, b[i:end]...)
		}
		i = end
	}
	return b
}
