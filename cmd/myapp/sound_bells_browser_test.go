package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

// The sale bell and the pickup bell in a real browser (#1192 WP05), with a
// stand-in AudioContext whose resume() the test can leave waiting, refuse or
// allow. Frames on one page are the browser's tabs: separate audio, shared
// storage. Neither bell may count an order as heard before its sound is
// scheduled.
const bellFakeAudio = `<script>
(() => {
  // mode: "ok" resumes, "blocked" resolves still suspended, "pending" waits, "reject" refuses.
  const fake = window.fake = { mode: new URLSearchParams(location.search).get("mode") || "ok", strikes: 0, waiting: [] };
  const node = () => ({ connect(n) { return n; }, start() {}, stop() {}, frequency: {}, gain: { setValueAtTime() {}, linearRampToValueAtTime() {}, exponentialRampToValueAtTime() {} } });
  window.AudioContext = class {
    constructor() { this.state = "suspended"; this.currentTime = 0; this.sampleRate = 8000; this.destination = {}; }
    addEventListener() {}
    resume() {
      if (fake.mode === "reject") return Promise.reject(new Error("NotAllowedError"));
      if (fake.mode === "pending") return new Promise((done) => fake.waiting.push(() => { this.state = "running"; done(); }));
      if (fake.mode === "ok") this.state = "running";
      return Promise.resolve();
    }
    createBuffer(c, length) { return { getChannelData: () => new Float32Array(length) }; }
    createBufferSource() { return node(); }
    createGain() { return node(); }
    createOscillator() { const o = node(); o.start = () => { fake.strikes++; }; return o; }
  };
  window.alertData = { latest: Number(new URLSearchParams(location.search).get("latest") || 0), open: 1 };
  window.polls = 0;
  window.fetch = async () => ({ ok: true, status: 200, json: async () => { window.polls++; return { ...window.alertData }; } });
})();
</script>`

const bellSalePage = `<div id="sale-bell" data-scope="w1u1" hidden><p id="sale-bell-status" role="status"></p>
<button id="sale-bell-play" type="button" hidden>Play sale sound</button>
<button id="sale-bell-mute" type="button">Turn sale sound off</button></div>
<script src="/static/js/sale-bell.js"></script>`

const bellPickupPage = `<section id="pickup-alert" hidden><button id="pickup-alert-toggle" type="button"></button>
<button id="pickup-alert-test" type="button"></button><p id="pickup-alert-status"></p></section>
<a id="pickup-action" hidden><span id="pickup-action-count"></span></a>
<script src="/static/js/pickup-alert.js"></script>`

const bellDriver = `<script>
(async () => {
  const failures = window.failures = [];
  const check = (ok, what) => { if (!ok) failures.push(what); };
  const tick = () => new Promise((r) => setTimeout(r, 30));
  const until = async (ok) => { for (let i = 0; i < 200 && !ok(); i++) await tick(); };
  const open = async (url, ready) => {
    const f = document.createElement("iframe");
    document.body.append(f);
    f.src = url;
    await new Promise((r) => { f.onload = r; });
    const w = f.contentWindow;
    const el = (id) => w.document.getElementById(id);
    if (ready) await until(() => w.polls >= ready);
    await tick();
    return { w, el, close: () => f.remove() };
  };
  const poll = async (tab) => {
    const n = tab.w.polls;
    tab.w.document.dispatchEvent(new tab.w.Event("visibilitychange"));
    await until(() => tab.w.polls > n);
    await tick();
  };
  try {
    localStorage.clear();
    const rung = (order) => localStorage.getItem("aumkeeper.saleRung.w1u1." + order);
    const sale = (order, mode) => open("/sale?order=" + order + "&mode=" + mode);

    // A resume that waits: Play is offered, nothing counts as heard, and the
    // tap rings once even though the older attempt resolves too.
    let t = await sale(1, "pending");
    check(!t.el("sale-bell").hidden && !t.el("sale-bell-play").hidden, "pending: Play is hidden");
    check(rung(1) === null, "pending: recorded as heard");
    t.el("sale-bell-play").click();
    t.w.fake.waiting.splice(0).forEach((go) => go());
    await tick();
    check(t.w.fake.strikes === 4, "pending: strikes " + t.w.fake.strikes + ", want 4 (one ring)");
    check(rung(1) !== null, "pending: not recorded after playing");
    check(t.el("sale-bell-play").hidden, "pending: Play still shown after playing");
    t.close();

    // A refused resume keeps Play and records nothing until sound plays.
    t = await sale(2, "reject");
    check(!t.el("sale-bell-play").hidden && rung(2) === null, "reject: heard without playback, or no Play");
    t.el("sale-bell-play").click();
    await tick();
    check(!t.el("sale-bell-play").hidden && rung(2) === null, "reject on tap: heard without playback, or no Play");
    t.w.fake.mode = "ok";
    t.el("sale-bell-play").click();
    await tick();
    check(t.w.fake.strikes === 4 && rung(2) !== null, "reject then allowed: did not ring");
    t.close();

    // Muting while the resume waits wins.
    t = await sale(3, "pending");
    t.el("sale-bell-mute").click();
    t.w.fake.waiting.splice(0).forEach((go) => go());
    await tick();
    check(t.w.fake.strikes === 0 && rung(3) === null, "mute during resume: rang or recorded");
    check(t.el("sale-bell-play").hidden, "mute: Play shown");
    t.el("sale-bell-mute").click();
    check(!t.el("sale-bell-play").hidden, "unmute: the unheard sale has no Play");
    t.close();

    const heard = () => localStorage.getItem("aumkeeper.pickupHeard.7");
    const page = (latest, mode) => "/pickup?latest=" + latest + "&mode=" + mode;
    const body = (tab) => tab.w.document.body.click();

    // First check in a browser with no orders: a baseline of zero, no ring.
    t = await open(page(0, "ok"), 1);
    body(t);
    await tick();
    check(heard() === "0" && t.w.fake.strikes === 0, "first visit: baseline " + heard());
    t.close();

    // Reopened after the first order: it rings, and counts only then.
    t = await open(page(1, "ok"), 1);
    check(heard() === "0", "reopen: heard before any sound");
    body(t);
    await tick();
    check(t.w.fake.strikes === 15 && heard() === "1", "reopen after zero baseline: strikes " + t.w.fake.strikes + " heard " + heard());
    t.close();

    // A silent tab polls first; the audible tab still rings, and the silent
    // one stays quiet once it wakes.
    const silent = await open(page(1, "blocked"), 1);
    const audible = await open(page(1, "ok"), 1);
    body(silent);
    body(audible);
    await tick();
    silent.w.alertData.latest = audible.w.alertData.latest = 2;
    await poll(silent);
    check(heard() === "1" && silent.w.fake.strikes === 0, "silent tab recorded the order as heard");
    await poll(audible);
    check(audible.w.fake.strikes === 15 && heard() === "2", "audible tab: strikes " + audible.w.fake.strikes);
    silent.w.fake.mode = "ok";
    body(silent);
    await tick();
    check(silent.w.fake.strikes === 0, "second ring for one order");
    await poll(audible);
    check(audible.w.fake.strikes === 15, "rang again on the next check");
    silent.close();
    audible.close();

    // First visit with orders already there does not ring.
    localStorage.clear();
    t = await open(page(5, "ok"), 1);
    body(t);
    await tick();
    check(t.w.fake.strikes === 0 && heard() === "5", "first visit rang for old orders");
    t.close();
  } catch (e) {
    failures.push(String(e && e.stack || e));
  }
  window.done = true;
})();
</script>`

func TestSoundBellsInBrowser(t *testing.T) {
	chrome := needChrome(t)
	mux := http.NewServeMux()
	mux.Handle("/static/", http.StripPrefix("/static/", http.FileServer(http.Dir("../../api/static"))))
	html := func(w http.ResponseWriter, body string) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, "<!doctype html><html><head><meta charset=utf-8><title>bells</title></head><body>%s</body></html>", body)
	}
	mux.HandleFunc("GET /run", func(w http.ResponseWriter, r *http.Request) { html(w, bellDriver) })
	mux.HandleFunc("GET /sale", func(w http.ResponseWriter, r *http.Request) {
		order, _ := strconv.Atoi(r.URL.Query().Get("order"))
		html(w, bellFakeAudio+strings.Replace(bellSalePage, "data-scope", `data-order="`+strconv.Itoa(order)+`" data-scope`, 1))
	})
	mux.HandleFunc("GET /pickup", func(w http.ResponseWriter, r *http.Request) {
		html(w, bellFakeAudio+strings.Replace(bellPickupPage, "hidden>", `data-workspace="7" hidden>`, 1))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	allocCtx, cancelAlloc := chromeAllocator(t.Context(), chrome)
	defer cancelAlloc()
	bctx, cancel := newChrome(t, allocCtx)
	defer cancel()
	if err := chromedp.Run(bctx, chromedp.Navigate(srv.URL+"/run")); err != nil {
		t.Fatal(err)
	}
	if err := waitTrue(bctx, `window.done === true`, 45*time.Second); err != nil {
		t.Fatal(err)
	}
	var failures []string
	if err := chromedp.Run(bctx, chromedp.Evaluate(`window.failures`, &failures)); err != nil {
		t.Fatal(err)
	}
	for _, f := range failures {
		t.Error(f)
	}
}
