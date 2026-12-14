package render

import (
	"html/template"
	"log"
)

// icons are 24×24 line icons drawn with the current text colour. They
// are served inline, so pages need no icon font from a third party.
var icons = map[string]string{
	"help":       `<circle cx="12" cy="12" r="9"/><path d="M9.6 9.3a2.5 2.5 0 0 1 4.8.9c0 1.7-2.4 2.2-2.4 3.8M12 17h.01"/>`,
	"home":       `<rect x="3" y="3" width="7" height="7" rx="1.6"/><rect x="14" y="3" width="7" height="7" rx="1.6"/><rect x="3" y="14" width="7" height="7" rx="1.6"/><rect x="14" y="14" width="7" height="7" rx="1.6"/>`,
	"staff":      `<rect x="3" y="5" width="18" height="15" rx="2"/><circle cx="9" cy="11" r="2.2"/><path d="M5.8 16.5c.6-1.6 1.8-2.4 3.2-2.4s2.6.8 3.2 2.4M14.5 10h4M14.5 13.5h3M9 5V3.5h6V5"/>`,
	"tasks":      `<circle cx="12" cy="12" r="9"/><path d="m8 12.5 2.7 2.7 5.8-5.7"/>`,
	"clock":      `<circle cx="12" cy="12" r="9"/><path d="M12 7v5l3.2 2"/>`,
	"calendar":   `<rect x="3.5" y="5" width="17" height="15.5" rx="2"/><path d="M3.5 10h17M8 3v4M16 3v4"/>`,
	"payroll":    `<rect x="2.5" y="6" width="19" height="12" rx="2"/><circle cx="12" cy="12" r="2.6"/><path d="M6 9.5v5M18 9.5v5"/>`,
	"customers":  `<circle cx="9" cy="8.5" r="3.2"/><path d="M3 19.5c.8-3 3.1-4.7 6-4.7s5.2 1.7 6 4.7M15.5 5.6a3 3 0 0 1 0 5.8M17.5 14.9c1.8.6 3 2.1 3.5 4.6"/>`,
	"person-add": `<circle cx="10" cy="8" r="3.3"/><path d="M3.5 20c.8-3.3 3.2-5 6.5-5 1.4 0 2.6.3 3.6.9M18 14v6M15 17h6"/>`,
	"box":        `<path d="M21 8 12 3 3 8v8l9 5 9-5z"/><path d="m3 8 9 5 9-5M12 13v8"/>`,
	"bag":        `<path d="M5 8h14l-1 12.5H6z"/><path d="M9 10V7a3 3 0 0 1 6 0v3"/>`,
	"cart":       `<circle cx="9" cy="20" r="1.4"/><circle cx="18" cy="20" r="1.4"/><path d="M2.5 3.5h3l2.4 11.2a1.5 1.5 0 0 0 1.5 1.2h8.4a1.5 1.5 0 0 0 1.5-1.1L21 7.5H6.4"/>`,
	"receipt":    `<path d="M5.5 3h13v18l-2.2-1.5L14 21l-2-1.5-2 1.5-2.3-1.5L5.5 21z"/><path d="M9 8h6M9 11.5h6M9 15h3.5"/>`,
	"bank":       `<path d="M3 9.5 12 4l9 5.5M4.5 20h15M6 10.5v7M10 10.5v7M14 10.5v7M18 10.5v7"/>`,
	"chart":      `<path d="M4 20h16M7 16.5v-5M12 16.5v-10M17 16.5v-8"/>`,
	"team":       `<circle cx="12" cy="8" r="3.2"/><path d="M6 20c.7-3.2 3-5 6-5s5.3 1.8 6 5"/><circle cx="4.8" cy="10" r="2"/><circle cx="19.2" cy="10" r="2"/>`,
	"card":       `<rect x="2.5" y="5" width="19" height="14" rx="2"/><path d="M2.5 10h19M6.5 15h4"/>`,
	"menu":       `<path d="M4 7h16M4 12h16M4 17h16"/>`,
	"chevron":    `<path d="m9 5 7 7-7 7"/>`,
	"plus":       `<path d="M12 5v14M5 12h14"/>`,
	"check":      `<path d="m5 12.5 4.5 4.5L19 7"/>`,
	"alert":      `<path d="M12 4 2.8 19.5h18.4z"/><path d="M12 10v4.2M12 17.2v.1"/>`,
	"logout":     `<path d="M14 4h4a2 2 0 0 1 2 2v12a2 2 0 0 1-2 2h-4M10 16l-4-4 4-4M6 12h10"/>`,
	"close":      `<path d="m6 6 12 12M18 6 6 18"/>`,
	"phone":      `<path d="M5 3.5h3.2l1.6 4.2-2.1 1.4a11 11 0 0 0 5.2 5.2l1.4-2.1 4.2 1.6V17a2.5 2.5 0 0 1-2.7 2.5A15.5 15.5 0 0 1 2.5 6.2 2.5 2.5 0 0 1 5 3.5z"/>`,
	"message":    `<path d="M4 5.5h16a1 1 0 0 1 1 1v10a1 1 0 0 1-1 1H9l-4.5 3.5V17.5H4a1 1 0 0 1-1-1v-10a1 1 0 0 1 1-1z"/>`,
	"mail":       `<rect x="3" y="5" width="18" height="14" rx="2"/><path d="m3.5 6.5 8.5 6.5 8.5-6.5"/>`,
	"edit":       `<path d="M4 20h4L19 9a2.8 2.8 0 0 0-4-4L4 16z"/><path d="m13.5 6.5 4 4"/>`,
	"trash":      `<path d="M4 7h16M9.5 7V4.5h5V7M6 7l1 13h10l1-13M10 11v5.5M14 11v5.5"/>`,
	"back":       `<path d="M15 5 8 12l7 7"/>`,
	"search":     `<circle cx="10.5" cy="10.5" r="6.5"/><path d="m20 20-4.5-4.5"/>`,
	"download":   `<path d="M12 4v11M7 10l5 5 5-5M5 20h14"/>`,
	"copy":       `<rect x="8" y="8" width="12" height="12" rx="2"/><path d="M16 8V6a2 2 0 0 0-2-2H6a2 2 0 0 0-2 2v8a2 2 0 0 0 2 2h2"/>`,
	"unlock":     `<rect x="5" y="11" width="14" height="10" rx="2"/><path d="M8 11V7a4 4 0 0 1 7.6-1.7"/>`,
	"camera":     `<path d="M3 8.5A2 2 0 0 1 5 6.5h2.6L9.3 4h5.4l1.7 2.5H19a2 2 0 0 1 2 2V18a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z"/><circle cx="12" cy="13" r="3.6"/>`,
	"mic":        `<rect x="9" y="3" width="6" height="11" rx="3"/><path d="M5.5 11a6.5 6.5 0 0 0 13 0M12 17.5V21M8.5 21h7"/>`,
	"link-off":   `<path d="M9.5 14.5 7 17a3 3 0 0 1-4.2-4.2l3-3a3 3 0 0 1 2.7-.8M14.5 9.5 17 7a3 3 0 0 1 4.2 4.2l-3 3a3 3 0 0 1-2.7.8M4 4l16 16"/>`,
}

// Icon returns the named icon as inline SVG, for {{ icon "clock" }}. The
// markup is fixed in this file, so it is safe to emit unescaped.
func Icon(name string) template.HTML {
	paths, ok := icons[name]
	if !ok {
		log.Printf("⚠️ unknown icon %q", name)
		return ""
	}
	return template.HTML(`<svg class="ic" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" focusable="false">` + paths + `</svg>`)
}
