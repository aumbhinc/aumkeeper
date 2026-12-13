from playwright.sync_api import sync_playwright
from pathlib import Path
import shutil

with sync_playwright() as w:
    b = w.chromium.launch(executable_path=shutil.which("chromium"))
    p = b.new_page(viewport={"width": 375, "height": 812})
    p.set_default_timeout(3000)
    p.on("pageerror", lambda e: print(e))
    calls = []

    def route(r):
        url = r.request.url
        if url.endswith("/ask.js"):
            r.fulfill(
                content_type="text/javascript",
                body=Path(__file__)
                .resolve()
                .parents[2]
                .joinpath("api/static/js/ask-aum.js")
                .read_text(),
            )
        elif url.endswith("/assistant/guide"):
            calls.append(r.request.post_data_json)
            r.fulfill(content_type="text/plain", body="Suggested")
        else:
            r.fulfill(
                content_type="text/html",
                body='<meta name="viewport" content="width=device-width"><input id="private" type="password"><input id="item" value="  Name    here"><script src="/ask.js" data-mode="workspace" data-ai="true"></script>',
            )

    p.route("**/*", route)
    p.goto("https://test.invalid/")
    p.click("#open")
    p.fill("#question", "products")
    p.click('button:has-text("Ask"):text-is("Ask")')
    p.wait_for_selector('a[href="/products"]')
    p.click("#close")
    p.focus("#private")
    p.click("#open")
    assert not p.is_visible("#tidy")
    p.click("#close")
    p.focus("#item")
    p.click("#open")
    p.click("#tidy")
    p.click("#apply")
    assert p.input_value("#item") == "Name here"
    p.wait_for_timeout(100)
    p.click("#item")
    p.click("#open")
    p.fill("#question", "Draft new copy")
    p.get_by_role("button", name="Ask Claude").click()
    p.wait_for_selector("#apply")
    assert p.input_value("#item") == "Name here"
    p.click("#apply")
    assert p.input_value("#item") == "Suggested"
    assert calls == [dict(question="Draft new copy", draft=True)]
    print("guide OK")
