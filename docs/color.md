# AumKeeper color standard

Owner decision, Dec 12 2026. Every page (app, public site, online store,
emails, receipts and PDFs) follows this. It extends rule 5 of
`docs/design-directive.md` (one AumKeeper experience).

## The idea

Every color means one thing. About 90% of a screen is neutral (white, grays,
ink), about 8% is the action color, and the brand colors are small touches.
If a screen looks colorful, something is competing with the main action.

| Token | Means | Light | Dark |
|---|---|---|---|
| `--action` | Act or buy: the one primary button per view | `#1e3a8a` navy, white text 10.4:1 | `#b8cfff` light blue, ink text 12.5:1 |
| `--action-hover` | | `#172e6e` (12.7:1) | `#d4e2ff` |
| `--brand` | Pomegranate: hunger for profit | `#b0262f` (6.6:1 on white) | `#ff6b7d` (6.2:1) |
| `--win` | Sunflower: abundance, wins | `#ffc512` fill, `#1f1600` text (11.3:1) | `#ffd34d` fill, ink text (13.7:1) |
| `--win-soft` | Quiet win badge | `#fff6d6` fill, `#5c4300` text (8.6:1) | `#3a2e00` fill, `#ffd34d` text (9.3:1) |
| `--text` | Text and money | `#0b0c0e` (19.6:1) | `#f5f5f7` (15.6:1) |
| `--text-muted` | Hints, secondary text | `#5f6672` (5.8:1; 5.4:1 on `--bg-2`) | `#a1a1a6` (6.6:1) |
| `--bg` / `--bg-2` | Page and quiet panels | `#ffffff` / `#f6f7f9` | `#1c1c1e` / `#2c2c2e` |
| `--line` | Hairlines (decoration only) | `#e6e8ec` | `#3a3a3c` |
| `--canvas` | App page background, behind cards | `#f6f7f9` | `#000000` |
| `--surface` | Cards, sheets and inputs on the canvas | `#ffffff` | `#1c1c1e` |
| `--fill` | Inset fills inside a card: search, segmented controls, quiet badges | `#eef0f3` | `#2c2c2e` |
| `--on-status` | Words on a filled `--done`, `--problem` or `--soon` button | `#ffffff` | `#0b0c0e` |
| `--field-border` | Input and control outlines | `#8b929d` (3.1:1) | `#8e8e93` (5.2:1) |
| `--problem` | Something is wrong | `#b91c1c` on `#fef2f2` (5.9:1) | `#fca5a5` (9.0:1) |
| `--soon` | Needs attention soon | `#c2410c` on `#fff7ed` (4.9:1) | `#fdba74` (10.1:1) |
| `--done` | Finished, paid, in stock | `#166534` on `#e3f6ee` (6.3:1) | `#86efac` (12.1:1) |
| `--review` | Waiting for someone's check | `#5b21b6` on `#f5f3ff` (8.2:1) | `#c4b5fd` (9.2:1) |

Contrast ratios are WCAG 2 and were measured, not estimated. Dark values are
against `#1c1c1e`.

## Store accents (Store Studio)

A shop owner may pick one accent for their public store pages from an approved set: navy (the default `--action`), pomegranate, forest, plum, teal and charcoal (`--store-<name>`, `-hover`, `-soft` in `tokens.css`). It replaces the action color on that store's pages only, never in the app. There is no free color picker, so no store can be made unreadable: `api/store_accent_test.go` checks each accent at WCAG AA in both modes (words on the fill and hover, the accent on cards, page and its tint).

## App pages and dark mode

App pages use the surface tokens above (plus `--bar`, `--scrim` and `--shadow`
for sticky headers, sheets and cards) and never define their own palette in a
`:root` block. A page opts into dark mode with `class="dark-ready"` on
`<html>` once every colour on it comes from tokens; the dark column is then
applied for it. Words on a filled action or status colour use `--on-action` or
`--on-status`, never `#fff`, because those fills turn light in dark mode.

Dark-ready today: Dashboard, New sale, Orders, Invoices, Customers, Staff,
Time clock, Timesheet, Payroll, Share catalog, Receipt, Business summary and
Ledger. The screenshot test captures every screen on a phone in dark mode as
well (docs/screenshots.md).

## Rules

1. **Navy is the only action color.** Buy, Add to order, Take order, Save and
   Mark done all look the same everywhere. One primary button per view; others
   are outlined or ghost buttons. Destructive actions are outlined in
   `--problem`, never filled navy.
2. **The logo** is a pomegranate rounded square with a white "A" and a
   sunflower border 1/16 of its width (2px at 32px). Favicons and app icons
   (`api/static/icons/`) are the only place colors may be written as hex
   outside `tokens.css`, because browsers draw them outside the page.
   Regenerate the PNG icons from `icon.svg` when the mark changes.
3. **Pomegranate is subtle.** Logo, the 3px brand line at the top of public
   and store pages, the selected item in the app menu, headlines on the public
   site. Never on buttons inside the app, never on prices or profit.
4. **Sunflower is rare.** Only for wins: best seller, best week, goal reached,
   all tasks done, first online order. Always a fill with dark text on it;
   sunflower text on white (1.7:1) is never allowed. Warnings are never yellow.
5. **Money is ink.** Prices, profit, totals and cash are `--text`. A loss may
   use `--problem` with a minus sign and the word "loss". Celebrate a good
   number with a sunflower badge beside it, not by coloring the number.
6. **Red means a problem.** `--problem` is only for errors, overdue work and
   failed payments.
7. **Color is never the only signal** (WCAG 1.4.1). Every status carries an
   icon and a word: ✓ Done, clock + Due today, ⚠ Overdue, eye + To check.
8. **Contrast:** text 4.5:1, large text (24px, or 18.7px bold) 3:1, controls,
   focus rings and icons that carry meaning 3:1 (WCAG 1.4.3 and 1.4.11).
9. **Every control has every state:** default, hover, pressed, keyboard focus
   (3px ring, 3:1), disabled (avoid where possible; explain why instead), and
   error.
10. **Dark mode is designed, not inverted.** Use the dark column. Saturated red
   and yellow are softened so they don't vibrate on dark backgrounds; navy
   buttons become light blue with ink text.
11. **Charts use their own palette,** never the status colors, and must be
    distinguishable with color blindness: `#1e3a8a`, `#0e7490`, `#7c3aed`,
    `#b45309`, `#64748b`, plus pattern or labels for more than five series.

## Outside the screen

- **Merchant store colors:** a merchant may choose an accent for their logo
  and header. The server checks it against white and refuses colors below
  3:1; the buy button stays navy so it always reads as the action.
- **Receipts, invoices and PDFs** must work in black and white on a thermal
  or grayscale printer: use words (PAID, OVERDUE), bold and icons.
- **Emails** use the light palette inline and must still read if Gmail or
  Outlook dark mode recolors them.
- **Culture:** many owners come from cultures where red means luck and
  prosperity. That's one more reason red is never the only warning signal.

## Checks before release

- Simulate color blindness (protanopia, deuteranopia, tritanopia) on new screens.
- Look at the page at full brightness on a budget Android phone, not only a laptop.
- No page defines its own colors: pages use the shared tokens only. CI
  should fail a PR that adds a new hex color outside the token file or
  drops text below 4.5:1 (to add with the tokens PR).
- Once the online store has real traffic, A/B test the buy button: contrast
  and wording first, color last.

## Why (research)

- Red on financial data makes people more risk-averse and pessimistic about
  future returns; black or blue does not (Bazley, Cronqvist and Mormann,
  *Management Science*). The effect is muted where red means prosperity and
  absent in color-blind people.
  https://papers.ssrn.com/sol3/papers.cfm?abstract_id=2992812
- The meaning of red depends on context: desirable in "want" contexts,
  threatening in achievement contexts (Elliot and Maier, color-in-context theory).
  https://www.frontiersin.org/articles/10.3389/fpsyg.2015.00368/full
- Yellow is linked to joy across 30 nations (Jonauskaite et al. 2020,
  *Psychological Science*), more strongly where there's less sunshine.
- No button color converts best everywhere; contrast with the rest of the page
  drives clicks. https://cxl.com/blog/which-color-converts-the-best/
- Blue sites earned more trust than green or black ones (Sasidharan 2010), and
  darker blue raised trust and booking intent (Broeder and Snijder 2019).
  Evidence on blue and trust is mixed, so treat it as a starting point to test.
- Red raises bidding in auctions but lowers offers in negotiations
  (Bagchi and Cheema 2013); fixed-price stores gain nothing from red near prices.
- Many popular color psychology effects failed to replicate (e.g. Gnambs 2020
  meta-analysis), so we use color for meaning and contrast, not to manipulate.
