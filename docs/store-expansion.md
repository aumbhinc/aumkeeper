# From one store to several

How to repeat a store's setup at the next one, and what must be true first. It uses only what AumKeeper does today, and says what is missing.

## Gate 1: is the first store ready to copy?

Go on only when all of these hold. Read the figures from the store's own pages, not from memory.

| Check | Where to look | Pass |
| --- | --- | --- |
| Four full weeks before the start are on record | Before and after | Sales, hours, waste and costs all say Good |
| Four full weeks since the start are on record | Before and after | "Now" covers 28 days |
| Required checks are done | Before and after | 95% or more on time, and the cause of each miss is known |
| No safety problem was left open | Your week | Nothing overdue or missed that a rule or safety asks for, no report still open, no critical repair older than 7 days |
| Nobody is alone when they shouldn't be | Can your crew do it? | No night is listed as short, and the nights checked reach the end of your schedule or two weeks |
| The extra work paid for itself | Your week, and the accountant's statement | The gain is larger than the extra pay, bills and AumKeeper's price |
| The people who do it want to keep it | Ask each shift | The owner and most staff say yes |

If one fails, fix the first store. A copy repeats the problem. If the gain can't be shown, say so: "no measurable gain yet" is a result.

## Gate 2: what to copy, and what never to

| Copy | Do again at each store |
| --- | --- |
| The library set, prepared fresh there | Place: state, city or outside city limits |
| Routines you wrote yourself: Routines, then "Download the ones you wrote yourself", then import there. Pick people again there, and check the readings' names | Shift times, kitchen hours and equipment |
| Times that worked, as a starting point | Who works at night. One person alone gets a different set |
| How you run the first week | The owner's approval, at that store |
| | The four weeks before. Never use another store's |

## Gate 3: one store at a time

1. **One pilot, then two, then four.** Go on only when the last ones pass Gate 1.
2. **Keep one similar store unchanged for four weeks when you can**, and compare the change at both. It is the only cheap way to tell the routines from the season.
3. **Compare each store with itself.** A highway store and a neighborhood store differ for reasons no routine changes.
4. **Stop a rollout** when a safety check is missed twice in a week for want of people, or when two stores in a row show no gain.

## What a group report may say

- Add up only stores whose figures are complete, and say how many were left out.
- Give the middle store and the range, not only the best one.
- Say what it cost: extra hours, repairs, and AumKeeper's price.
- Never use one owner's figures or name for another owner without their written yes.

## What AumKeeper can't do yet

- **One sign-in holds one business** (#468). An owner with two stores needs a second email address for the second store. Until that changes, don't promise more than one store under one login.
- **No report across stores** (#544), because every page reads one business. That wall is what keeps customers apart, so it needs its own design and review.
- **No stock moves between two businesses** (#458 covers places inside one business).
- **No net profit** from bills, pay and sales together. Use the accountant's statement.

## By kind of business

| Business | Set | Watch |
| --- | --- | --- |
| Gas station with store and kitchen | `gas-station-kitchen-24h` | One person at night, fuel tanks, fryer and hood |
| Gas station with store | `gas-station-24h` | One person at night, fuel tanks |
| Restaurant or takeaway | `restaurant` | Food temperatures, closing the kitchen |
| Store without fuel | `gas-station-24h`, with fuel pumps and fuel tanks left unticked. Read the fire and new-employee steps, which still mention fuel | Tobacco, alcohol and lottery rules |

A state that isn't listed gets federal rules only. Read that state's and city's rules before a store there turns anything on, and add them as a file in `internal/routines/jurisdictions`.
