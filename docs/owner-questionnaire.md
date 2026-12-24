# Owner questionnaire

One private link on which a business's owner confirms or corrects what AumKeeper has, on a phone, without signing in (#1570).

1. **Staff** open *Admin → Owner questionnaires*, find the business and choose *Make the link*. The link is shown once. They may prepare a question (what we have, a note) until the owner answers it. AumKeeper sends the owner nothing.
2. **The owner** opens the link, answers, adds photos and presses *Send answers* with their name and consent. Answers save as they go. The link works for 60 days.
3. **The team** gets one email when answers are sent, with no answers in it. A failed email is tried again every few minutes; sending again within an hour waits for that hour to pass. The page shows what is open, what the owner wasn't sure of, the files and the next step.
4. **The signed-in owner** opens `/online-store/answers`, sees each answer beside what is on the store, and ticks what to use. Only then does the store change.

**Never applied by the page:** sales tax, delivery, brand permission, other products, prices. People read those.

## Rules in the code
- The key is 32 random bytes. Only its SHA-256 is stored. It is in the query string of the first request, which the access log leaves out, then in an `HttpOnly` cookie for `/answers`.
- Every form names its questionnaire. A page left open from another business's link is refused.
- What we had (`known`), its source, the state (`open`, `confirmed`, `corrected`, `answered`, `unsure`) and the `answer` are separate columns.
- Only a **live** store's public details are filled in. Staff can't see a private store's details here.
- Photos become new JPEGs, upright and without camera details such as location. PDFs are kept for the menu only. Files are served to the business's owner and to platform admins, never through the link.
- The owner's approval names each answer they saw and what the store had then. If either changed since, nothing is saved.
- Pressing *Send* first saves what is still only typed and waits for every save and upload. If one fails, the page stays and names the question.

Questions live in `internal/domain/questionnaire.go`. Add a template there for another kind of business.
