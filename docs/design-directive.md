# AumKeeper design directive

Every page, module, form and workflow follows two ideas: design for the
**job the user is trying to get done** (Clayton Christensen, Jobs to Be
Done) and pursue **simplicity, focus and detail** (Steve Jobs).

**Deep functionality. Simple experience. Measurable business results.**

## Before building or changing a page, answer

- Who is the user, and what situation brings them here?
- What job are they trying to get done, and what outcome means success?
- What stops them from getting it done today?

Don't build pages that only display database fields.

## Rules

1. **Design for the job, not the database.**
2. **One clear purpose per page:** one obvious primary action, relevant
   secondary actions, a clear hierarchy, and clear success, error and
   loading feedback.
3. **Simple without losing power:** remove unneeded fields and clicks, use
   sensible defaults, reveal advanced options when they're needed, and never
   remove necessary functionality just to look minimal.
4. **Design the whole workflow:** start, find or enter information, decide,
   validate, act, confirm the result, handle exceptions, recover from errors.
5. **One AumKeeper experience:** shared design language, navigation, type and
   spacing, component behaviour, search and filters, forms and validation,
   permissions and feedback, and responsive behaviour.
6. **Preserve business integrity:** inspect what exists first; keep working
   logic, integrations, data relationships, permissions and validation; don't
   duplicate features or invent capabilities.
7. **Measure success:** task completion, time to complete, unneeded
   interactions, errors and corrections, comprehension, reliability,
   satisfaction. *(AumKeeper has no usage analytics yet, so for now this is
   judged in review and testing.)*
8. **Release standard:** a page isn't done because it looks done. It must be
   functional, tested, accessible, responsive, reliable and connected to the
   right business data.

Every page must answer: *does this make the user's work meaningfully easier
while helping the business reach its goal?* If not, redesign it.

## Color

All color follows `docs/color.md`: navy for actions, pomegranate (brand)
and sunflower (wins) as subtle accents, ink for money, and status colors
that always come with an icon and a word.

## Type, spacing and controls

All text, spacing, touch targets, icons and motion follow
`docs/type-and-layout.md`: the system font, 17px body text (16px minimum),
50–75 character lines, a 4px spacing scale and 44px tap targets.

## Commerce and public experiences

Merchant settings, publishing, storefront, cart, checkout and confirmation
must use shared AumKeeper design tokens and reusable components. Public
pages may use merchant branding and omit authenticated navigation, but
must retain consistent typography, spacing, controls, accessibility and
feedback. Never expose internal merchant data or controls on public pages.
Preserve entered values on recoverable errors and explain the next action.
Review desktop and mobile layouts, keyboard navigation, focus, contrast,
empty states and error recovery before release. Standalone prototype styles
are not a production design standard.
