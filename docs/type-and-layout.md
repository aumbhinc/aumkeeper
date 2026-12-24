# AumKeeper type and layout standard

Owner decision, Dec 12 2026. Companion to `docs/color.md`; extends rule 5 of
`docs/design-directive.md`. Applies to the app, public site, online store,
emails and PDFs.

## Font

**One family: the device's own system font.**

```css
--font: -apple-system, BlinkMacSystemFont, "SF Pro Text", "Segoe UI",
        Roboto, "Helvetica Neue", Arial, sans-serif;
--font-mono: ui-monospace, "SF Mono", "Cascadia Mono", "Roboto Mono",
             Menlo, Consolas, monospace;
```

- Zero download, so pages are fast on budget phones and weak store Wi-Fi,
  and text never flashes or jumps while a font loads.
- It looks native on every device (SF on Apple, Roboto on Android, Segoe on
  Windows), which is what owners already read all day.
- The brand comes from color, the logo and the words, not a custom typeface.
- `--font-mono` is only for codes people copy or compare character by
  character: SKUs, barcodes, order and invoice numbers, PINs. It separates
  0/O and 1/l/I.
- No decorative or "dyslexia" fonts.
- **One exception** (founder, 23 Dec 2026, #1497): a store that picks the
  "Fashion and boutique" layout has serif headings, from the serifs already on
  the shopper's device. Body text, prices and buttons keep `--font`, and
  nothing is downloaded.

## Size scale

All sizes in `rem` (1rem = 16px) so the browser's text size setting and zoom
work. Text must stay usable at 200% zoom.

| Token | Size | Line height | Weight | Use |
|---|---|---|---|---|
| `--text-display` | `clamp(2.25rem, 6vw, 4rem)` (36–64px) | 1.05 | 800 | Public page hero only |
| `--text-h1` | 2rem (32px), 1.75rem on phones | 1.15 | 700 | One per page: the page's job |
| `--text-h2` | 1.5rem (24px) | 1.2 | 700 | Sections |
| `--text-h3` | 1.25rem (20px) | 1.3 | 600 | Cards, groups |
| `--text-body` | 1.0625rem (17px) | 1.5 | 400 | Default for all reading text and inputs |
| `--text-small` | 0.9375rem (15px) | 1.45 | 400 | Hints, meta, dense tables |
| `--text-caption` | 0.8125rem (13px) | 1.4 | 600 | Badges and chips only; never paragraphs |
| `--text-number` | as context | | 700 | Key figures: profit, totals, counts |

Rules:

1. **Body text is 17px, never below 16px.** Inputs, selects and text areas
   are at least 16px so iPhones don't zoom the page when they're tapped.
   Nothing on any page is smaller than 13px.
2. **Line height 1.5 for reading text**, 1.05–1.3 for headings.
3. **Line length 50–75 characters** for paragraphs: `max-width: 66ch`. Never
   let text run the full width of a desktop screen.
4. **Weights:** 400 regular, 600 for labels and emphasis, 700 headings and key
   numbers, 800 public display only. No light or thin weights (they vanish on
   cheap screens and in sunlight).
5. **Sentence case everywhere.** No ALL CAPS labels; they read slower. Tiny
   badge text may use 600 weight instead.
6. **Headings:** slight negative tracking (`-0.02em` for h1/h2, `-0.035em` for
   display). Never add letter spacing to body text.
7. **Numbers:** `font-variant-numeric: tabular-nums` wherever numbers line up
   or update (tables, totals, timers, counts). Money in tables is
   right-aligned. Always show currency and thousands separators: `$1,234`, in the business's own currency ([currency.md](currency.md)).
8. **Text spacing must be overridable (WCAG 1.4.12):** nothing clips or
   overlaps when a user sets line height 1.5, paragraph spacing 2×,
   letter spacing 0.12em and word spacing 0.16em. Don't fix heights on
   text containers; let them grow.
9. **Words:** say what the user gets, verb first on buttons ("Take order",
   "Build my plan"), no "please", no "successfully", errors say what happened
   and what to do next.

## Spacing

A 4px base scale. Use only these values.

`--space-1` 4px · `--space-2` 8px · `--space-3` 12px · `--space-4` 16px ·
`--space-5` 24px · `--space-6` 32px · `--space-7` 48px · `--space-8` 64px ·
`--space-9` 96px

- Inside a control: 8–16px. Between related fields: 16–20px. Between groups:
  32px. Between page sections: 48px (app) or 96px (public site).
- Page content width: forms 720px, reading 66ch, app lists 1040px, public
  site 1120px. Side padding 20px on phones.

## Touch and controls

- **Every tap target is at least 44×44px** (buttons, links in lists, icons,
  checkboxes with their label), with at least 8px between neighbours.
- Primary button height 48–52px; secondary 44px.
- Labels always visible above the field (never placeholder-only). Hints sit
  under the field; errors under the hint, with an icon.
- Corner radius: `--radius-sm` 10px (inputs, small buttons), `--radius` 14px
  (buttons), `--radius-lg` 20px (cards), 999px (pills).

## Floating buttons

Floating buttons share one stack in the bottom-right corner (#892), set by the `--fab-*` tokens in `api/static/css/tokens.css`:

| Slot | Control |
|---|---|
| 1 (`--fab-slot-1`) | Aum, always the lowest |
| 2 (`--fab-slot-2`) | a page's own floating action (`data-fab="page"`), otherwise Send feedback |
| 3 (`--fab-slot-3`) | Send feedback, when the page has its own floating action |

- Give every floating control `data-fab` and a slot token. Never give it a pixel bottom of its own.
- A bar fixed along the bottom of a page gets `data-fab-bar`, and the page sets `--fab-lift` on `body` to the bar's height, so the whole stack moves up above it.
- `--fab-safe` is the bottom safe-area inset, and every slot includes it.
- `--fab-room` is the space left free at the end of every page, so the last field or button can always be scrolled out from under the stack.
- `TestFloatingButtonsOnPhones` (cmd/myapp) checks every page in the screenshot suite: at 360, 390 and 430px, light and dark, with a 34px safe area, and tabbing through with the keyboard.

## Icons

- One set only: the shared icon helper (`render.Icon`), outline, 1.8px stroke.
- 20px inline, 24px in buttons and navigation. Same color as the text beside it.
- An icon never stands alone without a visible word, except universally
  understood ones (close, search, more), which then need an `aria-label`.

## Motion

- 150–250ms, ease-out, for feedback only (press, open, appear). Nothing
  bounces, loops or moves to decorate.
- Respect `prefers-reduced-motion`: turn animation off.

## Checks before release

- Look at the page at 390px and 1280px, at 200% browser zoom, and with the
  text-spacing bookmarklet applied.
- Tap through it on a phone: no input zooms the page, every target is easy to hit.
- No new font families, sizes or spacing values outside these tokens (CI
  check added with the tokens PR).

## Why (research)

- Readability and comprehension improved as text grew up to 18pt; 10 and 12pt
  hurt comprehension (Rello, Pielot and Marcos, "Make It Big!", CHI 2016).
- US health-literacy guidance: at least 16px, larger for older readers, and
  line height 130–150%.
  https://odphp.health.gov/healthliteracyonline/design-easy-scanning/use-readable-font-thats-least-16-pixels
- Optimal line length for body text is 50–75 characters (Baymard).
  https://baymard.com/research-articles/line-length-readability
- WCAG 1.4.12 text spacing values.
  https://www.w3.org/WAI/WCAG22/Understanding/text-spacing
- iOS Safari zooms into inputs under 16px.
- "Dyslexia fonts" (OpenDyslexic, Dyslexie) did not improve reading and
  readers preferred mainstream fonts; a 2026 meta-analysis of 15 studies
  reviews the evidence (Azzarello et al., *Annals of Dyslexia*).
- Serif vs sans-serif on screen: no significant difference (IBM eye-tracking
  study, 2007), so we choose on speed and familiarity.
- Baymard: tap areas at least 7×7mm reduce tap errors.
