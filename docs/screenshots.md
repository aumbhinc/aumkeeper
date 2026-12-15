# Screenshots

Repeatable desktop (1280px), phone (390px) and phone dark-mode screenshots (and, for the public pages, desktop at 1440px) of the main screens (#390), for design reviews against the screen inventory in #349.

## Get them

- **GitHub:** Actions → **Screenshots** → *Run workflow*. It also runs on pull requests that change templates or styles. Download the `screenshots` artifact and open `index.html`.
- **Locally** (needs Chrome and a disposable Postgres, as for the other database tests):

  ```sh
  SCREENSHOT_DIR=/tmp/aum-screens TEST_DATABASE_URL=postgres://... \
    go test -count=1 -run '^TestScreenshots$' ./cmd/myapp
  open /tmp/aum-screens/index.html
  ```

  Set `CHROME_PATH` if Chrome isn't found, e.g. `/Applications/Google Chrome.app/Contents/MacOS/Google Chrome`.

Without `SCREENSHOT_DIR` the test is skipped, so normal test runs don't need a browser.

## What it covers

Every public marketing page (the sitemap's routes plus `/help`, the same list `TestPublicPagesAudit` checks) at 1280, 1440, 390 and 390 dark, first-run onboarding, an owner with data and a brand-new owner with empty pages, a staff member, a form error (validation recovery), a keyboard focus state, and the online store from catalog through cart and checkout to a placed pickup order.

Each screen lists the path it must end on and the heading it must show. A redirect, a sign-in page or an error page fails the run instead of producing a misleading picture.

`manifest.json` in the artifact records the commit (`GITHUB_SHA` in CI, `local` otherwise), the time, and for every picture its route, width and file name. Check it before judging a picture: it says which build you are looking at.

## Data

Everything is synthetic: a made-up "Corner Shop" with `.example` and `.test` addresses. Sign-in cookies are generated per run and set only inside the test browser; they are not written to the artifact. Never point the test at production data.

## Adding a screen

A new public page needs no entry here: add it to the sitemap and it is captured. For any other screen, add an entry to `screenshotScreens` in `cmd/myapp/screenshots_test.go` with its path, who it is viewed as (`owner`, `empty`, `member`, `fresh` or nobody) and the heading it must show. Seed any extra records in `seedScreenshotData`.
