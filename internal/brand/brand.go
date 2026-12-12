// Package brand holds AumKeeper's colors for output that can't use CSS:
// PDFs today, HTML email later. Values mirror api/static/css/tokens.css
// (light mode); brand_test.go fails if the two drift. Rules: docs/color.md.
package brand

import "fmt"

// RGB is a color as 0–255 channels.
type RGB struct{ R, G, B int }

// Hex returns the color as #rrggbb.
func (c RGB) Hex() string { return fmt.Sprintf("#%02x%02x%02x", c.R, c.G, c.B) }

var (
	Action     = RGB{0x1e, 0x3a, 0x8a} // navy: links and the one main action
	ActionSoft = RGB{0xe8, 0xed, 0xf8}
	Brand      = RGB{0xb0, 0x26, 0x2f} // pomegranate: logo and brand line
	Win        = RGB{0xff, 0xc5, 0x12} // sunflower: logo border and wins
	OnWin      = RGB{0x1f, 0x16, 0x00}
	WinSoft    = RGB{0xff, 0xf6, 0xd6}
	OnWinSoft  = RGB{0x5c, 0x43, 0x00}

	Text      = RGB{0x0b, 0x0c, 0x0e} // text and money
	TextMuted = RGB{0x5f, 0x66, 0x72}
	Bg        = RGB{0xff, 0xff, 0xff}
	Bg2       = RGB{0xf6, 0xf7, 0xf9}
	Line      = RGB{0xe6, 0xe8, 0xec}

	Problem     = RGB{0xb9, 0x1c, 0x1c}
	ProblemSoft = RGB{0xfe, 0xf2, 0xf2}
	Soon        = RGB{0xc2, 0x41, 0x0c}
	SoonSoft    = RGB{0xff, 0xf7, 0xed}
	Done        = RGB{0x16, 0x65, 0x34}
	DoneSoft    = RGB{0xe3, 0xf6, 0xee}
)

// Tokens maps each color to its CSS token name, for the drift test.
var Tokens = map[string]RGB{
	"--action": Action, "--action-soft": ActionSoft, "--brand": Brand,
	"--win": Win, "--on-win": OnWin, "--win-soft": WinSoft, "--on-win-soft": OnWinSoft,
	"--text": Text, "--text-muted": TextMuted, "--bg": Bg, "--bg-2": Bg2, "--line": Line,
	"--problem": Problem, "--problem-soft": ProblemSoft, "--soon": Soon, "--soon-soft": SoonSoft,
	"--done": Done, "--done-soft": DoneSoft,
}
