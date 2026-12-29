// Aum: the one assistant on every page (#604).
//
// One round button. Focus any field and Aum works on that field: it drafts,
// tidies or takes dictation into a suggestion, and nothing reaches the field
// until the person taps Use. With no field focused, Aum answers: the
// website helper on public pages (/assistant/ask), the command router in a
// workspace (/assistant/command). In a store it finds that store's products
// and changes the cart (/shop/{slug}/aum, #1746), with no AI model.
//
// Saying "Aum" wakes it, only after the person turns that on, only while
// the page is visible, with a visible listening dot.
//
// Attributes on this script tag: data-mode (public, workspace, shop),
// data-ai ("true" when field drafting may call /assistant/guide: signed-in
// workspaces only, and the server checks the plan on every request) and
// data-endpoint (where general questions go; empty for local help).
// Answers are written with textContent only, never as HTML.
(() => {
  if (document.querySelector("aum-guide")) return;
  const script = document.currentScript;
  const mode = script?.dataset.mode || "public";
  let ai = script?.dataset.ai === "true"; // turned off for this page once the server refuses the plan
  const endpoint = script?.dataset.endpoint || "";
  // A customer's page of a store, whatever its host; not the owner's pages or
  // previews, which have no cart and keep the local help.
  const store = mode === "shop" ? (location.pathname.match(/^\/shop\/([a-z0-9-]+)(?:\/|$)/) || [])[1] || "" : "";
  const Rec = window.SpeechRecognition || window.webkitSpeechRecognition;
  const WAKE_KEY = "aum-wake";

  const host = document.createElement("aum-guide");
  document.body.append(host);
  const root = host.attachShadow({ mode: "open" });
  root.innerHTML = `<style>
 :host{all:initial;font-family:var(--font,-apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,sans-serif);font-size:17px;line-height:1.45;color:var(--text,#0b0c0e)}
 /* The host is an empty block at the end of the page, as tall as the strip
    the round button floats over, so the last field, total or Save button can
    always be scrolled clear of it. */
 :host{display:block;height:var(--fab-room,calc(156px + env(safe-area-inset-bottom,0px)))}
 /* data-launcher="page": the page has its own button that opens Aum, so
    nothing floats over it (#1409). */
 :host(.in-page){height:0}
 :host(.in-page) #open{display:none}
 :host(.above-tabs){height:calc(var(--fab-room,156px) - 56px)}
 *{box-sizing:border-box}
 button,textarea{font:inherit;color:inherit}
 button{min-height:44px;border-radius:999px;border:1px solid var(--line,#e6e8ec);background:var(--bg,#fff);padding:0 18px;cursor:pointer;font-weight:600;font-size:15px}
 button:hover{background:var(--action-soft,#e8edf8)}
 button:focus-visible,textarea:focus-visible{outline:3px solid var(--focus,#1e3a8a);outline-offset:2px}
 .primary{background:var(--action,#1e3a8a);color:var(--on-action,#fff);border-color:transparent}
 .primary:hover{background:var(--action-hover,#172e6e)}
 /* Slot 1 of the shared floating-button stack (tokens.css, #892). */
 #open{position:fixed;right:var(--fab-edge,16px);bottom:var(--fab-slot-1,calc(84px + env(safe-area-inset-bottom,0px)));z-index:2147483000;width:60px;height:60px;padding:0;border-radius:50%;
   background:var(--action,#1e3a8a);color:var(--on-action,#fff);border:3px solid var(--win,#ffc512);box-shadow:0 6px 20px rgba(15,23,42,.22);
   font-size:17px;letter-spacing:.02em;transition:transform var(--dur,200ms) var(--ease,ease)}
 #open:hover{transform:scale(1.05)}
 /* Tucked (#1263): something the visitor can tap is under the button, so it
    slides right until only a tab as wide as the 16px page gutter shows. Tapping the
    tab still opens Aum. */
 #open.tucked,#open.tucked:hover{transform:translateX(60px)}
 #open .dot{position:absolute;top:2px;right:2px;width:12px;height:12px;border-radius:50%;background:var(--brand,#b0262f);border:2px solid var(--bg,#fff)}
 #open.field::after{content:"";position:absolute;inset:-6px;border-radius:50%;border:2px solid var(--action,#1e3a8a);opacity:.35}
 dialog{width:min(420px,94vw);max-height:88dvh;overflow:auto;border:0;border-radius:var(--radius-lg,20px);padding:20px;background:var(--bg,#fff);color:inherit;box-shadow:0 20px 60px rgba(15,23,42,.28)}
 dialog::backdrop{background:rgba(15,23,42,.35)}
 header{display:flex;align-items:center;justify-content:space-between;gap:8px}
 h2{margin:0;font-size:22px;letter-spacing:-.01em}
 .ctx{margin:4px 0 12px;color:var(--text-muted,#5f6672);font-size:15px}
 #log{display:grid;gap:8px;max-height:34dvh;overflow:auto;overflow-wrap:anywhere}
 :host(.store) #log{max-height:44dvh}
 #log p{margin:0;padding:10px 12px;border-radius:14px;background:var(--action-soft,#e8edf8);white-space:pre-wrap}
 #log p.me{background:var(--action,#1e3a8a);color:var(--on-action,#fff);margin-left:32px}
 #log p.bad{background:var(--problem-soft,#fef2f2);color:var(--problem,#b91c1c)}
 #log a{color:var(--action,#1e3a8a);font-weight:600;display:inline-flex;min-height:44px;align-items:center;margin-right:14px}
 .card{display:flex;align-items:center;gap:10px;padding:8px;border:1px solid var(--line,#e6e8ec);border-radius:14px}
 .card img{width:52px;height:52px;object-fit:cover;border-radius:10px;flex:none}
 .card div{flex:1;min-width:0}
 #log .card a{display:inline;min-height:0;margin:0}
 .card small{display:block}
 .card button{flex:none}
 .jobs{display:flex;flex-wrap:wrap;gap:8px;margin:12px 0 0}
 .jobs button{font-weight:500}
 form{margin-top:12px}
 .box{display:flex;gap:8px;align-items:flex-end;border:1px solid var(--field-border,#8b929d);border-radius:18px;padding:6px 6px 6px 14px}
 .box:focus-within{outline:3px solid var(--focus,#1e3a8a);outline-offset:1px}
 textarea{flex:1;border:0;outline:0;resize:none;background:transparent;font-size:17px;padding:8px 0;min-height:44px;max-height:30dvh}
 textarea:focus-visible{outline:0}
 #mic,#send{width:44px;padding:0;flex:none}
 #mic[aria-pressed="true"]{background:var(--brand,#b0262f);color:#fff;border-color:transparent}
 .hint{margin:8px 2px 0;font-size:15px;color:var(--text-muted,#5f6672);min-height:1.2em}
 #draft{margin-top:12px;padding:12px;border-radius:16px;background:var(--win-soft,#fff6d6)}
 #draft textarea{width:100%;background:var(--bg,#fff);border:1px solid var(--field-border,#8b929d);border-radius:12px;padding:10px;margin:6px 0 10px}
 .row{display:flex;flex-wrap:wrap;gap:8px}
 footer{margin-top:14px;padding-top:12px;border-top:1px solid var(--line,#e6e8ec);display:flex;align-items:center;justify-content:space-between;gap:8px;font-size:15px}
 label.wake{display:flex;gap:10px;align-items:center;min-height:44px;cursor:pointer}
 label.wake input{width:22px;height:22px}
 small{color:var(--text-muted,#5f6672);font-size:15px}
 [hidden]{display:none!important}
 .sr{position:absolute;width:1px;height:1px;overflow:hidden;clip:rect(0 0 0 0)}
 @media (prefers-reduced-motion:reduce){#open{transition:none}#open:hover{transform:none}}
 @media print{:host{display:none}}
 </style>
 <button id="open" aria-haspopup="dialog" aria-label="Open Aum">Aum<span class="dot" hidden></span></button>
 <dialog aria-labelledby="t">
  <header><h2 id="t">Aum</h2><span class="row"><button id="clear" hidden>Clear</button><button id="close" aria-label="Close Aum">Done</button></span></header>
  <p class="ctx" id="ctx"></p>
  <div id="log" role="log" aria-live="polite"></div>
  <div id="draft" hidden>
   <label for="sugg"><strong id="sugg-label">Suggestion</strong></label>
   <textarea id="sugg" rows="3"></textarea>
   <div class="row"><button id="use" class="primary">Use</button><button id="discard">Discard</button></div>
  </div>
  <div class="jobs" id="jobs" role="group" aria-label="Suggestions"></div>
  <form>
   <div class="box">
    <label class="sr" for="q" id="q-label">Ask Aum</label>
    <textarea id="q" rows="1" maxlength="500" autocomplete="off" enterkeyhint="send"></textarea>
    <button type="button" id="mic" aria-pressed="false" aria-label="Speak" hidden>🎙</button>
    <button id="send" class="primary" aria-label="Send">↑</button>
   </div>
   <p class="hint" id="hint" role="status"></p>
  </form>
  <footer>
   <label class="wake" id="wake-row" hidden><input type="checkbox" id="wake"> Wake with “Aum”</label>
   <small id="privacy"></small>
  </footer>
 </dialog>`;

  const $ = (id) => root.getElementById(id);
  const modal = root.querySelector("dialog");
  const open = $("open");
  // On phones the app's tab bar already keeps 56px (plus the safe area) free
  // at the end of the page; only the strip above it is added here.
  const tabs = document.querySelector(".appnav-tabs");
  const room = () => host.classList.toggle("above-tabs", !!tabs && getComputedStyle(tabs).display !== "none");
  room();
  addEventListener("resize", room);
  const q = $("q");
  const log = $("log");
  let field = null; // the input Aum is working on
  let original = null; // its value when Aum opened
  let busy = null; // AbortController of the request in flight

  // ---- Memory: the conversation follows the person across pages (#904) ----
  // Kept in this browser tab only (sessionStorage), under the page's
  // storage scope ("w<business>u<user>", like drafts, #547), so another
  // account on the same device never sees it. A workspace page removes
  // other scopes' conversations; signing out removes them all. Field
  // drafts are never kept. A public-page conversation moves into the
  // signed-in one only when the sign-in was started from this browser in
  // the last 30 minutes, and only once (the email link may open a new tab,
  // so that one copy waits in localStorage). It is adopted only on the page
  // the sign-in lands on, in the tab that finished it (a one-time mark set
  // when the sign-in link or code form is sent); any other workspace page,
  // such as an account that was already signed in, deletes it unused.
  // Store devices (staff PIN sessions) render no scope, so nothing is kept
  // there and a store page adopts nothing. Nothing new goes to the server.
  const scope = /^w\d+u\d+$/.test(script?.dataset.scope || "") ? script.dataset.scope : "";
  const MEM = "aum.chat.";
  const HANDOFF = MEM + "handoff";
  const MAX_ITEMS = 40;
  const MAX_TEXT = 2000;
  const HANDOFF_MS = 30 * 60 * 1000;
  // Set in this tab when the sign-in link or two-factor code is sent; the
  // next page in the tab is the one the sign-in lands on.
  const LANDING = "aum.landing";
  const LANDING_MS = 2 * 60 * 1000;
  const memKey = mode === "workspace" ? (scope ? MEM + scope : "") : mode === "public" ? MEM + "public" : store ? MEM + "shop." + store : "";
  const tab = (() => {
    try {
      return sessionStorage;
    } catch {
      return null;
    }
  })();
  const disk = (() => {
    try {
      return localStorage;
    } catch {
      return null;
    }
  })();
  function readItems(raw) {
    try {
      const v = JSON.parse(raw || "[]");
      return Array.isArray(v) ? v.filter((i) => i && (typeof i.t === "string" || Array.isArray(i.l))).slice(-MAX_ITEMS) : [];
    } catch {
      return [];
    }
  }
  let memory = memKey && tab ? readItems(tab.getItem(memKey)) : [];
  function saveMemory() {
    if (!memKey || !tab) return;
    memory = memory.slice(-MAX_ITEMS);
    try {
      if (memory.length) tab.setItem(memKey, JSON.stringify(memory));
      else tab.removeItem(memKey);
    } catch {}
  }
  function forgetAll() {
    memory = [];
    try {
      for (const k of Object.keys(tab || {})) if (k.startsWith(MEM)) tab.removeItem(k);
      tab?.removeItem(LANDING);
      disk?.removeItem(HANDOFF);
    } catch {}
  }
  function remember(item) {
    if (field || !memKey) return; // drafts for a field are never kept
    memory.push(item);
    saveMemory();
    const c = root.getElementById("clear");
    if (c) c.hidden = false;
  }
  // Read and remove the landing mark on every page, so it is good for the
  // one page that follows the sign-in and no other.
  const landed = (() => {
    try {
      const at = Number(tab?.getItem(LANDING) || 0);
      tab?.removeItem(LANDING);
      return at > 0 && Date.now() >= at && Date.now() - at <= LANDING_MS;
    } catch {
      return false;
    }
  })();
  try {
    // A workspace page keeps only its own person's conversation in this tab.
    if (mode === "workspace" && tab) {
      for (const k of Object.keys(tab)) if (k.startsWith(MEM) && k !== memKey) tab.removeItem(k);
    }
    const h = JSON.parse(disk?.getItem(HANDOFF) || "null");
    if (h && (typeof h.at !== "number" || Date.now() - h.at > HANDOFF_MS || Date.now() < h.at)) disk.removeItem(HANDOFF);
    else if (h && mode === "workspace") {
      // Once, and only into the account that just signed in, on the page its
      // sign-in landed on. Any other workspace page (an account that was
      // already signed in, a store device) deletes it unused.
      disk.removeItem(HANDOFF);
      if (landed && scope && !memory.length) {
        memory = readItems(JSON.stringify(h.items));
        if (memory.length) memory.push({ t: "You're signed in now. Ask about your business here.", c: "" });
        saveMemory();
      }
    }
  } catch {}
  // Signing out forgets every kept conversation; starting a sign-in from a
  // public page lets that conversation follow the person in.
  document.addEventListener(
    "submit",
    (e) => {
      const action = e.target?.getAttribute?.("action") || "";
      if (/\/(auth\/logout|store\/signout)$/.test(action)) forgetAll();
      else if (/\/auth\/(verify|two-factor)$/.test(action) && mode === "public") {
        try {
          tab?.setItem(LANDING, String(Date.now()));
        } catch {}
      }
      else if (/\/auth\/start$/.test(action) && mode === "public") {
        // The newest sign-in started in this browser owns the handoff: one
        // started with no conversation removes an earlier person's copy.
        try {
          if (memory.length) disk?.setItem(HANDOFF, JSON.stringify({ at: Date.now(), items: memory }));
          else disk?.removeItem(HANDOFF);
        } catch {}
      }
    },
    true,
  );

  // ---- Which fields Aum may help with ----
  const SENSITIVE =
    /passw|passcode|(?:^|[^a-z])pin(?:[^a-z]|$)|otp|one.time|credit|debit|card|cc-|cvv|cvc|security.code|secret|token|ssn|social.security|tax.?id|routing|bank|account.number|api.?key|verification/i;
  const TEXT_TYPES = ["text", "search", "url", "tel", "email", "number", "date", "time", "datetime-local", "month", "week"];
  function label(el) {
    return (
      el.getAttribute("aria-label") ||
      el.labels?.[0]?.textContent.replace(/\s+/g, " ").trim().slice(0, 60) ||
      el.placeholder ||
      el.name ||
      "this field"
    );
  }
  function eligible(el) {
    if (store) return false; // in a store Aum shops; it doesn't fill in boxes
    if (!el?.matches?.("textarea,input") || el.matches(":disabled,[readonly],[hidden]") || el.closest("[data-no-assistant]"))
      return false;
    if (el.tagName === "INPUT" && !TEXT_TYPES.includes(el.type)) return false;
    return !SENSITIVE.test([el.id, el.name, el.autocomplete, el.placeholder, el.getAttribute("aria-label"), el.labels?.[0]?.textContent].join(" "));
  }
  const writable = () => field && field.isConnected && eligible(field) && field.value === original;
  const prose = () => field && (field.tagName === "TEXTAREA" || ["text", "search"].includes(field.type));

  function track(e) {
    if (e.target === host || modal.open) return;
    field = eligible(e.target) ? e.target : null;
    open.classList.toggle("field", !!field);
    open.setAttribute("aria-label", field ? "Open Aum for " + label(field) : "Open Aum");
    clear();
  }
  document.addEventListener("focusin", track);

  // Never cover the control being used, whether or not Aum can help with it:
  // while one is focused and under the button, the button waits at the top.
  function clear() {
    open.style.top = open.style.bottom = "";
    const el = document.activeElement;
    // Buttons count only when reached by keyboard, so tapping one doesn't make the button jump.
    if (el && el !== host && !modal.open && el.matches?.("input,select,textarea,[contenteditable],:is(button,a,summary):focus-visible")) {
      const f = el.getBoundingClientRect(), b = home();
      if (f.bottom >= b.top && f.top <= b.bottom && f.right >= b.left && f.left <= b.right) {
        open.classList.remove("tucked");
        open.style.top = "12px";
        open.style.bottom = "auto";
        return;
      }
    }
    open.classList.toggle("tucked", !modal.open && coversTappable());
  }

  // Where the round button sits when it isn't tucked: its box less however
  // far it has slid right now, read from the live transform so a slide still
  // animating is measured correctly and measuring never untucks it.
  function home() {
    const b = open.getBoundingClientRect();
    let dx = 0;
    try { dx = new DOMMatrixReadOnly(getComputedStyle(open).transform).m41 || 0; } catch { dx = 0; }
    return { top: b.top, bottom: b.bottom, left: b.left - dx, right: b.right - dx };
  }
  // Is a control the visitor can tap under the button's home spot (#1263)?
  // On a phone that is usually a store tile's Add button. Samples the centre
  // and four inset points; the guide itself is skipped.
  const TAPPABLE = "a[href],button,input:not([type=hidden]),select,textarea,summary,label,[role=button],[contenteditable=true]";
  function coversTappable() {
    const b = home(), i = 10;
    const pts = [[(b.left + b.right) / 2, (b.top + b.bottom) / 2], [b.left + i, b.top + i], [b.right - i, b.top + i], [b.left + i, b.bottom - i], [b.right - i, b.bottom - i]];
    return pts.some(([x, y]) => {
      if (x < 0 || y < 0 || x >= innerWidth || y >= innerHeight) return false;
      const under = document.elementsFromPoint(x, y).find((e) => e !== host && !host.contains(e));
      return !!under?.closest?.(TAPPABLE);
    });
  }
  addEventListener("resize", () => clear(), { passive: true });
  // The first screen counts too: a store's first Add button can sit under
  // the button before anyone scrolls. Again once images have moved things.
  requestAnimationFrame(clear);
  addEventListener("load", () => clear(), { once: true });
  document.addEventListener("focusout", () => setTimeout(clear));
  let clearing = false;
  addEventListener("scroll", () => {
    if (clearing) return;
    clearing = true;
    requestAnimationFrame(() => { clearing = false; clear(); });
  }, { passive: true });

  // A tap can put a new control under the button without any scroll: the
  // cart sheet slides in, or its payment step replaces the cart. Look again
  // once the page has changed, and again when a slide ends.
  document.addEventListener("click", () => requestAnimationFrame(clear));
  document.addEventListener("transitionend", () => clear());

  // ---- The job each page exists for (jobs to be done) ----
  function jobs() {
    const path = location.pathname;
    if (field) {
      const name = label(field).toLowerCase();
      const list = [];
      if (ai && prose()) list.push(field.value.trim() ? "Improve this" : /descr|note|message|about/.test(name) ? "Write it for me" : "Suggest a value");
      if (prose() && field.value.trim()) list.push("Tidy");
      return list;
    }
    if (store) return ["What’s in my cart?", "How does pickup work?", "When do I pay?"];
    if (mode === "shop") return ["How does pickup work?", "When do I pay?"];
    if (mode === "workspace") {
      if (path.startsWith("/dashboard")) return ["What was my gross profit today?", "Sell 2 green tea for cash"];
      if (path.startsWith("/addproduct")) return ["How should I price this?"];
      if (path.startsWith("/addorder")) return ["Sell 2 green tea for cash"];
      return ["What was my gross profit today?"];
    }
    if (path.startsWith("/pricing")) return ["What's included?", "Can I pay in person?"];
    return ["What does AumKeeper cost?", "Does it fit my shop?", "How do I start?"];
  }
  function showJobs() {
    const box = $("jobs");
    box.replaceChildren();
    for (const text of jobs()) {
      const b = document.createElement("button");
      b.type = "button";
      b.textContent = text;
      b.onclick = () => {
        if (text === "Tidy") return propose(original.trim().replace(/[ \t]+/g, " ").replace(/\n{3,}/g, "\n\n"));
        if (field) return draft(text === "Improve this" ? "Improve this text. Keep its meaning and facts." : "Write a good value for this field.");
        q.value = text;
        ask();
      };
      box.append(b);
    }
  }

  // ---- Conversation ----
  function show(text, who) {
    const p = document.createElement("p");
    p.textContent = text;
    if (who) p.className = who;
    log.append(p);
    log.scrollTop = log.scrollHeight;
    return p;
  }
  function say(text, who, keep = true) {
    // Problems (no connection, busy, signed out) belong to the moment they
    // happened, so they are not carried to the next page.
    if (keep && text && text !== "…" && who !== "bad") remember({ t: String(text).slice(0, MAX_TEXT), c: who === "me" ? "me" : "" });
    return show(text, who);
  }
  function safeLinks(list) {
    return (list || [])
      // Same-site paths only: "//" and "/\\" both lead to another site.
      .filter((l) => typeof l?.href === "string" && l.href[0] === "/" && l.href[1] !== "/" && l.href[1] !== "\\" && typeof l.label === "string")
      .map((l) => ({ label: l.label.slice(0, 80), href: l.href.slice(0, 300) }))
      .slice(0, 6);
  }
  function links(list, keep = true) {
    const safe = safeLinks(list);
    if (!safe.length) return;
    if (keep) remember({ l: safe });
    const p = document.createElement("p");
    for (const l of safe) {
      const a = document.createElement("a");
      a.href = l.href;
      a.textContent = l.label;
      p.append(a);
    }
    log.append(p);
  }
  function hint(text) {
    $("hint").textContent = text || "";
  }

  function openAum(viaWake) {
    if (!eligible(field) || !field?.isConnected) field = null;
    original = field ? field.value : null;
    log.replaceChildren();
    talk = { last: talk.last }; // earlier choices are no longer on screen
    // Without a field, pick the conversation up where the person left it.
    if (!field) {
      for (const i of memory) {
        if (Array.isArray(i.l)) links(i.l, false);
        else show(i.t, i.c === "me" ? "me" : "");
      }
    }
    $("clear").hidden = !!field || !memory.length;
    $("draft").hidden = true;
    $("ctx").textContent = field
      ? "Working on " + label(field) + ". You review before anything changes."
      : mode === "shop"
        ? store ? "Tell me what you’d like. I can find it and put it in your cart." : "Help with shopping and pickup."
        : mode === "workspace"
          ? "Ask a question or tell me what to record."
          : "Ask anything about AumKeeper.";
    $("q-label").textContent = field ? "What should Aum write for " + label(field) + "?" : "Ask Aum";
    q.placeholder = field ? (ai ? "Say what you want here" : "Say or type the value") : store ? "Add 2 coffees…" : "Ask or tell Aum…";
    q.value = "";
    hint("");
    $("jobs").hidden = false;
    showJobs();
    if (!modal.open) modal.showModal();
    q.focus();
    if (viaWake) {
      chime();
      listen();
    }
  }
  function closeAum() {
    stopListening();
    if (shopping) cartChanged = true; // the answer is still on its way
    busy?.abort();
    if (modal.open) modal.close();
    // These pages show the cart itself, so open it as it is now. Never
    // reload: a cart or checkout page can be the answer to a form, and
    // reloading would send that form, an order included, a second time.
    if (cartChanged && /\/cart(\/checkout)?$/.test(location.pathname)) return location.assign("/shop/" + store + "/cart");
    const back = field;
    field = original = null;
    open.classList.remove("field");
    open.style.top = open.style.bottom = "";
    if (back?.isConnected) back.focus();
    else (launcher || open).focus();
    wakeResume();
  }
  open.onclick = () => openAum(false);
  // A page may hold Aum's button itself. Without one the round button stays.
  const launcher = script?.dataset.launcher === "page" ? document.querySelector("[data-aum-open]") : null;
  if (launcher) {
    host.classList.add("in-page");
    launcher.hidden = false;
    launcher.onclick = () => openAum(false);
  }
  $("close").onclick = closeAum;
  modal.addEventListener("cancel", (e) => {
    e.preventDefault();
    closeAum();
  });

  // ---- Suggestions for a field: nothing changes until Use ----
  function propose(value) {
    if (!writable()) return say("The field changed or is gone. Close Aum and try again.", "bad");
    $("sugg-label").textContent = "Suggestion for " + label(field);
    $("sugg").value = value;
    $("draft").hidden = false;
    $("sugg").focus();
  }
  $("discard").onclick = () => {
    $("draft").hidden = true;
    q.focus();
  };
  $("use").onclick = () => {
    if (!writable()) return say("The field changed. Close Aum and open it again.", "bad");
    const value = $("sugg").value;
    const test = field.cloneNode(false);
    test.value = value;
    if (!value.trim() || !test.value || !test.checkValidity() || (field.maxLength >= 0 && value.length > field.maxLength))
      return say("That doesn't fit this field. Check the format and length.", "bad");
    const target = field;
    target.value = test.value;
    target.dispatchEvent(new Event("input", { bubbles: true }));
    target.dispatchEvent(new Event("change", { bubbles: true }));
    field = target;
    closeAum();
  };

  // hold keeps Send off for the wait the provider asked for (#959).
  let held = 0;
  function hold(seconds) {
    const until = Date.now() + Math.min(Math.ceil(seconds), 60) * 1000;
    clearInterval(held);
    const send = $("send");
    const tick = () => {
      const left = Math.ceil((until - Date.now()) / 1000);
      if (left <= 0) {
        clearInterval(held);
        held = 0;
        send.disabled = false;
        send.setAttribute("aria-label", "Send");
        return;
      }
      send.disabled = true;
      send.setAttribute("aria-label", "Send, available in " + left + " seconds");
    };
    tick();
    held = setInterval(tick, 1000);
  }

  // Each question has its own key. Repeating one that got no answer sends
  // the same key, so the model isn't asked, or paid, twice (#1583). Only for two
  // minutes: later, the same question deserves a new answer.
  const KEY_LIFE = 120000;
  let unanswered = { text: "", key: "", at: 0 };
  function keyFor(text) {
    if (unanswered.text !== text || Date.now() - unanswered.at > KEY_LIFE) {
      const random = window.crypto && crypto.randomUUID ? crypto.randomUUID() : Date.now().toString(36) + Math.random().toString(36).slice(2);
      unanswered = { text, key: random, at: Date.now() };
    }
    return unanswered.key;
  }

  async function post(url, body, key) {
    busy?.abort();
    const call = (busy = new AbortController());
    const timer = setTimeout(() => call.abort(), 30000);
    $("send").disabled = true;
    const thinking = say("…");
    try {
      const res = await fetch(url, {
        method: "POST",
        credentials: "same-origin",
        headers: { "Content-Type": "application/json", Accept: "application/json, text/plain", ...(key && { "Idempotency-Key": key }) },
        body: JSON.stringify(body),
        signal: call.signal,
      });
      if (res.status === 429) throw Object.assign(Error(), { kind: "busy" });
      return res;
    } finally {
      clearTimeout(timer);
      thinking.remove();
      $("send").disabled = !!held;
    }
  }

  async function draft(request) {
    if (!writable()) return say("The field changed or is gone. Close Aum and try again.", "bad");
    if (!ai) return propose(request); // dictation and typing become the suggestion
    const context = "Field: " + label(field) + ".\nCurrent value: " + (original || "(empty)") + "\nRequest: " + request;
    try {
      const res = await post("/assistant/guide", { question: context.slice(0, 600), draft: true });
      // Free plan (402) or an account that cannot use Aum (403): the server
      // refused before any model call. Say why and stop offering AI drafts.
      if (res.status === 402 || res.status === 403) {
        ai = false;
        const r = await res.json().catch(() => ({}));
        return say((r.message || "Drafting with AI is part of Intelligent.") + " You can still type or dictate the value here.");
      }
      // A session that ended is redirected to a page; never offer that as a draft.
      if (res.redirected) return say("Sign in again to draft with Aum. You can still type or dictate.", "bad");
      if (res.status === 504) throw Error(); // too slow: more words would not help (#1659)
      const text = res.ok ? (await res.text()).trim() : "";
      if (!text) return say("I need a little more to go on. Say what it's for, or type it yourself.");
      propose(text);
    } catch (e) {
      if (e.name !== "AbortError") say(e.kind === "busy" ? "That's a lot at once. Wait a minute." : "Aum can't reach AI right now. You can still type or dictate.", "bad");
    }
  }

  async function ask() {
    if (held) return; // the provider asked us to wait (#959); Send shows it
    const text = q.value.trim();
    if (!text) return q.focus();
    q.value = "";
    say(text, "me");
    if (field) return draft(text);
    if (store) return shop({ text });
    if (!endpoint) return local(text);
    try {
      const res = await post(endpoint, { text }, keyFor(text));
      // A sign-in that ended is redirected to a page (#906).
      if (res.redirected) return say("Your sign-in has ended. Reload the page and sign in again.", "bad");
      const fault = { kind: "error", message: "Something went wrong on our side. Try again." };
      // Never show a raw error, or nothing at all (#906).
      let r = await res.json().catch(() => fault);
      if (!r || !r.kind || (r.kind === "error" && !r.message)) r = fault;
      if (r.kind !== "error") unanswered = { text: "", key: "", at: 0 };
      const p = say(r.message || "", r.kind === "error" || r.kind === "denied" ? "bad" : "");
      if (r.retry_after > 0) hold(r.retry_after); // provider busy (#959)
      if (!r.message) p.remove();
      const extra = [...(r.links || []), ...(r.profit?.sources || [])];
      if (r.draft?.id) extra.unshift({ label: "Review and confirm", href: "/dashboard?draft=" + encodeURIComponent(r.draft.id) + "#aum" });
      else if (r.kind === "sale_draft" || r.kind === "invoice_draft") extra.unshift({ label: "Open in Aum on the dashboard", href: "/dashboard#aum" });
      links(extra);
    } catch (e) {
      if (e.name !== "AbortError") say(e.kind === "busy" ? "That's a lot of questions. Wait a minute." : "No connection, or it took too long. Try again.", "bad");
    }
  }
  // ---- A customer's store (#1746) ----
  // talk is what the last answer was about, so "the second one", "yes" and
  // "make it 3" work. The server checks every product in it again.
  let talk = {};
  let cartChanged = false;
  let shopping = false;
  async function shop(request) {
    if (shopping) return; // one at a time: a second tap never adds twice
    shopping = true;
    const tapped = root.activeElement;
    lockCards();
    try {
      const res = await post("/shop/" + store + "/aum", { ...request, talk });
      const r = await res.json().catch(() => null);
      if (!r || typeof r.message !== "string") {
        // A page newer than the server answering it.
        if ((res.status === 404 || res.status === 405) && request.text) return local(request.text);
        throw Error();
      }
      if (r.kind === "error") return say(r.message, "bad");
      talk = r.talk || {};
      const p = say(r.message);
      $("jobs").hidden = true; // the answer gets their room
      cards(r.products);
      links(r.links);
      if (r.cart?.changed) {
        cartChanged = true;
        cartLink(r.cart);
      }
      // The start of the answer, not its end: on a phone it can be long.
      log.scrollTop = p.offsetTop - log.offsetTop;
    } catch (e) {
      if (e.name === "AbortError" && !modal.open) return;
      if (e.kind === "busy") return say("That's a lot at once. Wait a minute.", "bad");
      // The change may have arrived though its answer didn't.
      cartChanged = true;
      say("No connection, or it took too long. Check your cart before you try again.", "bad");
      links([{ label: "Review cart", href: "/shop/" + store + "/cart" }], false);
    } finally {
      shopping = false;
      lockCards();
      if (tapped?.isConnected) tapped.focus({ preventScroll: true }); // a disabled button loses it
    }
  }
  function lockCards() {
    for (const b of log.querySelectorAll(".card button")) b.disabled = shopping;
  }
  function cards(list) {
    for (const c of (list || []).slice(0, 12)) {
      const card = document.createElement("div");
      card.className = "card";
      if (typeof c.photo === "string" && c.photo.startsWith("/shop/" + store + "/photo/")) {
        const img = document.createElement("img");
        img.src = c.photo;
        img.alt = "";
        card.append(img);
      }
      const about = document.createElement("div");
      const [link] = safeLinks([{ label: String(c.name), href: c.href }]);
      const name = document.createElement(link ? "a" : "strong");
      name.textContent = c.name;
      if (link) name.href = link.href;
      const note = document.createElement("small");
      note.textContent = c.price + " · " + c.note;
      about.append(name, note);
      card.append(about);
      if (c.do) {
        const b = document.createElement("button");
        b.type = "button";
        const verb = { remove: "Remove", set: "Choose" }[c.do.verb] || "Add";
        b.textContent = verb + (verb === "Add" && c.do.quantity > 1 ? " " + c.do.quantity : "");
        b.setAttribute("aria-label", b.textContent + " " + c.name);
        b.onclick = () => shop({ do: c.do });
        card.append(b);
      }
      log.append(card);
    }
  }
  // The store page's own Cart link shows the new count and total.
  function cartLink(cart) {
    const a = document.querySelector("a.commerce-cart-link");
    if (!a) return;
    const icon = a.querySelector("svg");
    const sum = document.createElement("span");
    sum.className = "shop-cart-sum";
    if (cart.count) sum.textContent = " · " + cart.count + (cart.count === 1 ? " item" : " items") + " · " + cart.total;
    a.replaceChildren(...(icon ? [icon] : []), "Cart" + (cart.count && document.querySelector(".shop-kitchen") ? " (" + cart.count + ")" : ""), sum);
  }

  root.querySelector("form").onsubmit = (e) => {
    e.preventDefault();
    stopListening();
    ask();
  };
  q.addEventListener("keydown", (e) => {
    if (e.key === "Enter" && !e.shiftKey && !e.isComposing) {
      e.preventDefault();
      root.querySelector("form").requestSubmit();
    }
  });

  // Local answers when there is no AI endpoint (and always in a shop).
  function local(text) {
    const t = text.toLowerCase();
    if (mode === "shop") {
      if (/pay|price|cost|card|cash/.test(t)) return say("You pay the store when you pick up your order. Nothing is charged online.");
      return say("Choose items, review your cart, then place the order for pickup. To change an order, contact the store.");
    }
    if (/cost|price|plan/.test(t)) return say("Pricing has the plans."), links([{ label: "See pricing", href: "/pricing" }]);
    if (/margin|profit/.test(t)) return say("Work out margin from price and cost."), links([{ label: "Margin calculator", href: "/tools/profit-margin-calculator" }]);
    if (/sale|order|sell/.test(t) && mode === "workspace") return say("Start a sale here."), links([{ label: "New order", href: "/addorder" }]);
    say("Help has setup guides and answers.");
    links([{ label: "Help", href: "/help" }]);
  }

  // ---- Voice: dictation, and the optional "Aum" wake word ----
  let rec = null; // dictation
  function listen() {
    if (!Rec || rec) return;
    stopWake();
    rec = new Rec();
    rec.lang = document.documentElement.lang || "en-US";
    rec.interimResults = true;
    const base = q.value.trim();
    rec.onresult = (e) => {
      let said = "";
      for (const r of e.results) said += r[0].transcript;
      q.value = (base ? base + " " : "") + said.trim();
    };
    rec.onerror = (e) =>
      hint(
        {
          "not-allowed": "The microphone is off for this site. You can type instead.",
          "no-speech": "I didn't hear anything. Tap the mic to try again.",
          "audio-capture": "No microphone found. You can type instead.",
          network: "Voice needs a connection. You can type instead.",
        }[e.error] || "Voice stopped. You can type instead.",
      );
    rec.onend = () => {
      rec = null;
      $("mic").setAttribute("aria-pressed", "false");
      if ($("hint").textContent === "Listening…") hint(q.value.trim() ? "Check the words, then send." : "");
    };
    $("mic").setAttribute("aria-pressed", "true");
    hint("Listening…");
    try {
      rec.start();
    } catch {
      rec.onend();
    }
  }
  function stopListening() {
    rec?.stop();
  }
  if (Rec) {
    $("mic").hidden = false;
    $("mic").onclick = () => (rec ? stopListening() : listen());
  }

  // A soft "Aum" tone: a low fundamental with gentle overtones.
  function chime() {
    try {
      const A = window.AudioContext || window.webkitAudioContext;
      if (!A) return;
      const ctx = new A(), now = ctx.currentTime, out = ctx.createGain();
      ctx.resume?.();
      out.gain.setValueAtTime(0.0001, now);
      out.gain.exponentialRampToValueAtTime(0.16, now + 0.08);
      out.gain.exponentialRampToValueAtTime(0.0001, now + 1.1);
      out.connect(ctx.destination);
      for (const [f, g] of [[136.1, 1], [272.2, 0.5], [408.3, 0.25]]) {
        const o = ctx.createOscillator(), v = ctx.createGain();
        o.frequency.value = f;
        v.gain.value = g;
        o.connect(v).connect(out);
        o.start(now);
        o.stop(now + 1.15);
      }
      setTimeout(() => ctx.close(), 1400);
    } catch {}
  }

  let wake = null;
  const WAKE = /(?:^|\s)(?:hey\s+|ok\s+)?(?:aum|om|ohm|aom|aum\.)(?=\s|$|[,.!?])/i;
  const wakeOn = () => {
    try {
      return localStorage.getItem(WAKE_KEY) === "on";
    } catch {
      return false;
    }
  };
  function startWake() {
    if (!Rec || wake || rec || modal.open || document.hidden || !wakeOn()) return;
    wake = new Rec();
    wake.lang = document.documentElement.lang || "en-US";
    wake.continuous = true;
    wake.interimResults = true;
    wake.onresult = (e) => {
      for (let i = e.resultIndex; i < e.results.length; i++) {
        const said = e.results[i][0].transcript;
        if (WAKE.test(said)) {
          const rest = said.replace(WAKE, " ").trim();
          stopWake();
          field = eligible(document.activeElement) ? document.activeElement : field;
          openAum(true);
          if (rest) q.value = rest;
          return;
        }
      }
    };
    wake.onerror = (e) => {
      if (e.error === "not-allowed" || e.error === "service-not-allowed") setWake(false);
    };
    wake.onend = () => {
      wake = null;
      open.querySelector(".dot").hidden = true;
      setTimeout(startWake, 800); // keep listening while the page is open
    };
    try {
      wake.start();
      open.querySelector(".dot").hidden = false;
      open.title = "Aum is listening for its name";
    } catch {
      wake = null;
    }
  }
  function stopWake() {
    if (!wake) return;
    const w = wake;
    wake = null;
    w.onend = null;
    w.abort();
    open.querySelector(".dot").hidden = true;
    open.title = "";
  }
  const wakeResume = () => setTimeout(startWake, 400);
  function setWake(on) {
    try {
      localStorage.setItem(WAKE_KEY, on ? "on" : "off");
    } catch {}
    $("wake").checked = on;
    if (!on) stopWake();
  }
  if (Rec && mode !== "shop") {
    $("wake-row").hidden = false;
    $("wake").checked = wakeOn();
    $("wake").onchange = () => {
      setWake($("wake").checked);
      hint($("wake").checked ? "Say “Aum” any time this page is open. The red dot shows Aum is listening." : "Aum no longer listens for its name.");
    };
    document.addEventListener("visibilitychange", () => (document.hidden ? stopWake() : wakeResume()));
    wakeResume();
  }

  $("clear").onclick = () => {
    memory = [];
    talk = {};
    saveMemory();
    // Clear also drops a copy waiting for a sign-in to finish (#1330 review).
    try {
      disk?.removeItem(HANDOFF);
    } catch {}
    log.replaceChildren();
    $("clear").hidden = true;
    q.focus();
  };
  host.classList.toggle("store", !!store);
  if (store)
    $("privacy").textContent =
      "What you type is sent to AumKeeper to search this store and update your cart. It isn’t stored or sent to an AI service." +
      (Rec ? " The mic uses your browser’s own speech service." : "") +
      " This conversation stays in this tab until you tap Clear.";
  else $("privacy").textContent =
    (endpoint || ai ? "Aum uses AI, which can be wrong. Leave out private details." : "Local help. Nothing you type is sent.") +
    // On a shared computer, say where the conversation is kept (#904).
    // Signed-in pages only: on a public page, starting a sign-in can keep a
    // copy for the new tab, so a tab-only promise wouldn't be true there.
    (mode === "workspace" && memKey ? " This conversation stays in this browser tab until you tap Clear or sign out." : "");
})();
