from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
import os
import subprocess, io, json, claude
from PIL import Image


class App(BaseHTTPRequestHandler):
    def do_GET(self):
        files = {"/": "index.html", "/invoice.js": "invoice.js", "/app.js": "app.js"}
        if self.path not in files:
            return self.send_error(404)
        self.send_response(200)
        self.send_header(
            "Content-Type",
            "text/html; charset=utf-8" if self.path == "/" else "text/javascript",
        )
        self.send_header(
            "Content-Security-Policy",
            "default-src 'self'; style-src 'self' 'unsafe-inline'; frame-ancestors 'none'",
        )
        self.end_headers()
        self.wfile.write(Path(__file__).with_name(files[self.path]).read_bytes())

    def do_POST(self):
        try:
            n = int(self.headers.get("Content-Length", 0))
        except ValueError:
            return self.send_error(400)
        if self.path == "/ask":
            if (
                self.headers.get("Content-Type") != "application/json"
                or not 0 < n <= 16000
            ):
                return self.send_error(400)
            try:
                status, out = claude.interpret(json.loads(self.rfile.read(n)))
            except Exception:
                status, out = 502, {
                    "error": "Cannot verify a Claude response. Please try again."
                }
            self.send_response(status)
            self.send_header("Content-Type", "application/json")
            self.send_header("Cache-Control", "no-store")
            self.end_headers()
            return self.wfile.write(json.dumps(out).encode())
        if (
            self.path != "/scan"
            or not 0 < n < 8000000
            or self.headers.get("Content-Type") != "image/jpeg"
        ):
            return self.send_error(400)
        try:
            im = Image.open(io.BytesIO(self.rfile.read(n)), formats=["JPEG"])
            if im.width * im.height > 5000000:
                raise ValueError()
            b = io.BytesIO()
            im.convert("L").save(b, "PNG")
            out = subprocess.run(
                ["tesseract", "stdin", "stdout", "--psm", "6"],
                input=b.getvalue(),
                capture_output=True,
                timeout=20,
                check=True,
            ).stdout
        except Exception:
            return self.send_error(422)
        self.send_response(200)
        self.send_header("Content-Type", "text/plain")
        self.end_headers()
        self.wfile.write(out)


if __name__ == "__main__":
    ThreadingHTTPServer(
        ("127.0.0.1", int(os.getenv("PORT", "3100"))), App
    ).serve_forever()
