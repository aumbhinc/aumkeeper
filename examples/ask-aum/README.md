# Ask Aum preview

Run this example locally with Python 3.12, Pillow and Tesseract with English language data. From this directory run `python -m pip install Pillow`, then `python server.py` and visit http://127.0.0.1:3100.

Try **Sell 2 green tea**, approve the draft, then choose **Gross profit**. Try the sample invoice or a test photo with one product, quantity and unit cost per line. Correct OCR errors and remove headers before approval. New products need a selling price when sold. Refresh to clear the session.

Use synthetic data only. Inventory and approvals live in the browser. This example has no authentication, persistent ledger or production integrations. Keep the server on loopback. OCR runs on the local server. Dictation can use the browser vendor's speech service.

Claude is disabled by default. To test custom requests later, set ENABLE_CLAUDE=1 and ANTHROPIC_API_KEY in the server environment and optionally override ANTHROPIC_MODEL. Custom requests send the text and product names to Anthropic and can incur charges. Preset commands always run locally.

Run `python test_api.py` for mocked response validation. For the mobile test start the server with default settings, install Playwright for Python, Chromium and DejaVu Sans, then run `python check.py`.
