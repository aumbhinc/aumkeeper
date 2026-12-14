import io, shutil
from playwright.sync_api import sync_playwright, expect
from PIL import Image, ImageDraw, ImageFont

im = Image.new("RGB", (600, 110), "white")
ImageDraw.Draw(im).text(
    (12, 20),
    "Honey 6 $5.25",
    font=ImageFont.truetype("DejaVuSans.ttf", 42),
    fill="black",
)
buf = io.BytesIO()
im.save(buf, format="JPEG")
with sync_playwright() as w:
    b = w.chromium.launch(
        executable_path=shutil.which("chromium"), args=["--no-sandbox"]
    )
    p = b.new_page(viewport={"width": 375, "height": 810})
    p.set_default_timeout(5000)
    p.on("pageerror", lambda e: print(e))
    assert p.goto("http://127.0.0.1:3100/").status == 200
    p.fill("#q", "custom request")
    p.click("#ask .go")
    p.wait_for_selector('#answer:text("offline")')
    p.click("#ideas button")
    p.fill("#qty", "9")
    assert p.is_disabled("#approve")
    p.click("#cancelEdit")
    assert p.inner_text("#units") == "20"
    p.click("#ideas button")
    p.evaluate(
        "document.querySelector('#approve').click();document.querySelector('#approve').click()"
    )
    assert p.inner_text("#gross") == "$5.00"
    assert p.inner_text("#units") == "18"
    p.click("text=Gross profit")
    assert "$5.00" in p.inner_text("#answer")
    p.click("#photo")
    p.click("#sample")
    assert p.inner_text("#total") == "$89.50"
    p.click("#save")
    assert p.inner_text("#units") == "44"
    p.set_input_files(
        "#file", dict(name="sample.jpg", mimeType="image/jpeg", buffer=buf.getvalue())
    )
    expect(p.locator("#msg")).to_contain_text("Check the extracted text")
    assert "Honey 6 $5.25" in p.input_value("#raw")
    print("Mobile checks passed")
