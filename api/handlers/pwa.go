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
// the phone is offline, with a short page saying so instead of the
// browser's error.
const serviceWorker = `"use strict";
const OFFLINE = '<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Offline · AumKeeper</title><style>body{font:17px -apple-system,BlinkMacSystemFont,"Segoe UI",sans-serif;display:grid;place-items:center;min-height:90vh;margin:0;padding:24px;text-align:center;color:#0b0c0e}@media(prefers-color-scheme:dark){body{background:#000;color:#f2f2f7}}button{font:inherit;font-weight:600;margin-top:16px;min-height:44px;padding:0 20px;border:0;border-radius:12px;background:#0a66ff;color:#fff}</style></head><body><div><h1>You\'re offline</h1><p>AumKeeper needs an internet connection. Your data is safe.</p><button onclick="location.reload()">Try again</button></div></body></html>';
self.addEventListener("install", () => self.skipWaiting());
self.addEventListener("activate", (e) => e.waitUntil(self.clients.claim()));
self.addEventListener("fetch", (e) => {
  if (e.request.mode !== "navigate") return;
  e.respondWith(fetch(e.request).catch(() =>
    new Response(OFFLINE, { status: 503, headers: { "Content-Type": "text/html; charset=utf-8", "Cache-Control": "no-store" } })));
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
