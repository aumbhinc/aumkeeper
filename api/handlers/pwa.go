package handlers

import (
	"net/http"
)

// The web app manifest and service worker that let AumKeeper be added to
// a phone's home screen and open like an app (#65). Both are served from
// the site root: the service worker's scope is the folder it's served
// from, so /sw.js can cover every page.

// manifest describes the installed app. start_url opens the dashboard;
// signed-out visitors are sent to sign in from there.
const manifest = `{
  "name": "AumKeeper",
  "short_name": "AumKeeper",
  "description": "Run your shop: orders, products, customers and staff.",
  "id": "/dashboard",
  "start_url": "/dashboard?source=homescreen",
  "scope": "/",
  "display": "standalone",
  "orientation": "any",
  "background_color": "#ffffff",
  "theme_color": "#ffffff",
  "icons": [
    {"src": "/static/icons/icon-192.png", "sizes": "192x192", "type": "image/png", "purpose": "any"},
    {"src": "/static/icons/icon-512.png", "sizes": "512x512", "type": "image/png", "purpose": "any"},
    {"src": "/static/icons/maskable-512.png", "sizes": "512x512", "type": "image/png", "purpose": "maskable"},
    {"src": "/static/icons/icon.svg", "sizes": "any", "type": "image/svg+xml", "purpose": "any"}
  ]
}
`

// serviceWorker never caches pages: every page holds one business's
// private data, so it always comes from the network. It only answers when
// a page can't be loaded, with a short page instead of the browser's error.
//
// A page that came from a form is different (#1607). Going Back to one
// fails here even with internet, because the browser won't send the form
// again by itself; and when the connection drops while saving, nobody knows
// whether it was saved. So that page never offers to reload, which would
// send the form again: it asks to check first and links to the page the
// form was on.
const serviceWorker = `"use strict";
const page = (title, body) => '<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>' + title + ' · AumKeeper</title><style>body{font:17px -apple-system,BlinkMacSystemFont,"Segoe UI",sans-serif;display:grid;place-items:center;min-height:90vh;margin:0;padding:24px;text-align:center;color:#0b0c0e}@media(prefers-color-scheme:dark){body{background:#000;color:#f2f2f7}}button,.b{font:inherit;font-weight:600;display:inline-block;box-sizing:border-box;margin-top:16px;min-height:44px;padding:10px 20px;border:0;border-radius:12px;background:#1e3a8a;color:#fff;text-decoration:none}</style></head><body><div><h1>' + title + '</h1>' + body + '</div></body></html>';
const OFFLINE = page("You\'re offline", '<p>AumKeeper needs an internet connection. Your data is safe.</p><button onclick="location.reload()">Try again</button>');
const formPage = (referrer) => {
  try {
    const u = new URL(referrer);
    if (u.origin === self.location.origin && !u.pathname.startsWith("//"))
      return (u.pathname + u.search).replace(/[&<>"']/g, (c) => "&#" + c.charCodeAt(0) + ";");
  } catch (e) {}
  return "/dashboard";
};
const SENT = (referrer) => page("This page can\'t be shown again", '<p>It was the answer to a form. If you were saving something, check whether it is there before you save it again.</p><a class="b" href="' + formPage(referrer) + '">Continue</a>');
self.addEventListener("install", () => self.skipWaiting());
self.addEventListener("activate", (e) => e.waitUntil(self.clients.claim()));
self.addEventListener("fetch", (e) => {
  if (e.request.mode !== "navigate") return;
  const get = e.request.method === "GET";
  e.respondWith(fetch(e.request).catch(() =>
    new Response(get ? OFFLINE : SENT(e.request.referrer), { status: 503, headers: { "Content-Type": "text/html; charset=utf-8", "Cache-Control": "no-store" } })));
});
`

// Manifest serves GET /manifest.webmanifest.
func Manifest(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/manifest+json")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	w.Write([]byte(manifest))
}

// ServiceWorker serves GET /sw.js. It's never cached long, so updates
// reach phones on their next visit.
func ServiceWorker(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Service-Worker-Allowed", "/")
	w.Write([]byte(serviceWorker))
}
