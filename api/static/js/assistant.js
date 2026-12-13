// Command bar: "Ask or tell AumKeeper" (#570). See partials/assistant_bar.html.
// Server answers are rendered with textContent only, never as HTML.
(function () {
  "use strict";
  document.querySelectorAll("[data-assistant]").forEach(setup);
  // Public pages: the Ask button opens the helper's dialog.
  document.querySelectorAll("[data-ak-open]").forEach(function (b) {
    var dlg = document.querySelector(".ak-dialog");
    if (!dlg || !dlg.showModal) { b.hidden = true; return; }
    b.addEventListener("click", function () {
      dlg.showModal();
      var t = dlg.querySelector("textarea");
      if (t) t.focus();
    });
    dlg.querySelectorAll("[data-ak-close]").forEach(function (c) {
      c.addEventListener("click", function () { dlg.close(); b.focus(); });
    });
  });

  function setup(root) {
    var endpoint = root.getAttribute("data-endpoint");
    var form = root.querySelector("form");
    var input = root.querySelector("textarea");
    var send = root.querySelector(".ak-send");
    var mic = root.querySelector(".ak-mic");
    var micLabel = root.querySelector(".ak-mic-label");
    var micStatus = root.querySelector(".ak-mic-status");
    var out = root.querySelector(".ak-result");
    var busy = false;

    form.addEventListener("submit", function (e) {
      e.preventDefault();
      submit();
    });
    // Enter sends; Shift+Enter is a new line. The line break that some
    // keyboards still deliver after a handled Enter is dropped.
    var sentByEnter = false;
    input.addEventListener("keydown", function (e) {
      sentByEnter = false;
      if (e.key === "Enter" && !e.shiftKey && !e.isComposing) {
        e.preventDefault();
        sentByEnter = true;
        submit();
      }
    });
    input.addEventListener("beforeinput", function (e) {
      if (sentByEnter && (e.inputType === "insertLineBreak" || e.inputType === "insertParagraph" ||
          (e.inputType === "insertText" && (e.data === "\n" || e.data === "\r")))) {
        e.preventDefault();
      }
      sentByEnter = false;
    });
    // On phones, keep the box above the keyboard.
    input.addEventListener("focus", function () {
      setTimeout(function () { input.scrollIntoView({ block: "center", behavior: "auto" }); }, 300);
    });
    root.querySelectorAll("[data-example]").forEach(function (b) {
      b.addEventListener("click", function () {
        input.value = b.getAttribute("data-example");
        input.focus();
      });
    });
    setupDictation();

    function submit() {
      var text = input.value.trim();
      if (busy) return;
      if (!text) {
        show({ kind: "clarify", message: "Type or say what you need first." });
        input.focus();
        return;
      }
      busy = true;
      send.disabled = true;
      send.textContent = "Working…";
      clear();
      out.appendChild(p("Working on it…"));
      var ctl = window.AbortController ? new AbortController() : null;
      var timer = setTimeout(function () { if (ctl) ctl.abort(); }, 30000);
      fetch(endpoint, {
        method: "POST",
        credentials: "same-origin",
        headers: { "Content-Type": "application/json", "Accept": "application/json" },
        body: JSON.stringify({ text: text }),
        signal: ctl ? ctl.signal : undefined
      }).then(function (res) {
        if (res.status === 429) {
          return { kind: "error", retry: true, message: "Too many requests at once. Wait a minute, then try again." };
        }
        return res.json().catch(function () {
          return { kind: "error", retry: true, message: "Something went wrong on our side. Your words are still here; try again." };
        });
      }, function () {
        return { kind: "error", retry: true, message: "No connection, or it took too long. Your words are still here; try again." };
      }).then(function (result) {
        show(result);
      }).finally(function () {
        clearTimeout(timer);
        busy = false;
        send.disabled = false;
        send.textContent = "Send";
      });
    }

    function show(r) {
      clear();
      var bad = r.kind === "error" || r.kind === "denied";
      out.classList.toggle("ak-bad", bad);
      out.appendChild(p(r.message || "", "ak-msg"));
      if (r.kind === "profit_answer" && r.profit) profit(r.profit);
      if (r.kind === "sale_draft" && r.sale) sale(r.sale);
      if (r.kind === "invoice_draft" && r.invoice) invoice(r.invoice);
      links(r.links);
      if (r.retry) {
        var again = document.createElement("button");
        again.type = "button";
        again.className = "ak-btn";
        again.textContent = "Try again";
        again.addEventListener("click", submit);
        out.appendChild(again);
      }
    }

    function profit(q) {
      var grid = el("div", "ak-figures");
      grid.appendChild(figure("Net sales", usd(q.net_sales)));
      grid.appendChild(figure("Cost of goods", q.gross_profit == null ? "Incomplete" : usd(q.cost)));
      grid.appendChild(figure("Gross profit", q.gross_profit == null ? "Not available" : usd(q.gross_profit)));
      grid.appendChild(figure("Margin", q.margin == null ? "—" : q.margin.toFixed(1) + "%"));
      out.appendChild(grid);
      out.appendChild(p(range(q), "ak-note"));
      if (q.note) out.appendChild(p(q.note, "ak-note"));
      links(q.sources);
    }

    function sale(s) {
      var ul = el("ul", "ak-lines");
      s.lines.forEach(function (l) { ul.appendChild(row(l.name, "× " + l.quantity)); });
      out.appendChild(ul);
      var extra = [];
      if (s.customer) extra.push("Customer: " + s.customer);
      if (s.payment) extra.push("Paid by: " + s.payment);
      if (extra.length) out.appendChild(p(extra.join(" · "), "ak-note"));
      out.appendChild(p("Nothing has been recorded yet.", "ak-note"));
    }

    function invoice(inv) {
      if (inv.supplier) out.appendChild(p("Supplier: " + inv.supplier, "ak-note"));
      var ul = el("ul", "ak-lines");
      inv.lines.forEach(function (l) {
        ul.appendChild(row(l.description, l.quantity + " × " + usd(Math.round(l.unit_cost * 100))));
      });
      out.appendChild(ul);
      out.appendChild(p("Nothing has been received yet.", "ak-note"));
    }

    function links(list) {
      if (!list || !list.length) return;
      var nav = el("div", "ak-links");
      list.forEach(function (l) {
        // Only links back into this app.
        if (typeof l.href !== "string" || l.href.charAt(0) !== "/" || l.href.charAt(1) === "/") return;
        var a = document.createElement("a");
        a.href = l.href;
        a.textContent = l.label;
        nav.appendChild(a);
      });
      out.appendChild(nav);
    }

    function range(q) {
      var opts = { month: "short", day: "numeric", year: "numeric", timeZone: "UTC" };
      var f = new Date(q.first_day + "T00:00:00Z").toLocaleDateString(undefined, opts);
      var l = new Date(q.last_day + "T00:00:00Z").toLocaleDateString(undefined, opts);
      var days = f === l ? f : f + " – " + l;
      return "Shop dates: " + days + ". " + q.sales + (q.sales === 1 ? " completed sale." : " completed sales.");
    }

    function setupDictation() {
      var Rec = window.SpeechRecognition || window.webkitSpeechRecognition;
      if (!Rec || !mic) return; // typing still works
      mic.hidden = false;
      var rec = null;
      var base = "";
      mic.addEventListener("click", function () {
        if (rec) { rec.stop(); return; }
        rec = new Rec();
        rec.lang = document.documentElement.lang || "en-US";
        rec.interimResults = true;
        rec.continuous = false;
        base = input.value.trim();
        rec.onresult = function (e) {
          var said = "";
          for (var i = 0; i < e.results.length; i++) said += e.results[i][0].transcript;
          input.value = (base ? base + " " : "") + said.trim();
        };
        rec.onerror = function (e) {
          var msg = {
            "not-allowed": "Microphone access is off. You can type instead, or allow the microphone in your browser settings.",
            "service-not-allowed": "Dictation is not available in this browser. You can type instead.",
            "no-speech": "I didn't hear anything. Tap Speak to try again, or type.",
            "audio-capture": "No microphone was found. You can type instead.",
            "network": "Dictation needs a connection. You can type instead."
          }[e.error] || "Dictation stopped. You can type instead.";
          micStatus.textContent = msg;
        };
        rec.onend = function () {
          rec = null;
          mic.setAttribute("aria-pressed", "false");
          micLabel.textContent = "Speak";
          if (!micStatus.textContent || micStatus.textContent === "Listening… tap Stop when you're done.") {
            micStatus.textContent = input.value.trim() ? "Check the words, fix anything that's wrong, then press Send." : "";
          }
          input.focus();
        };
        micStatus.textContent = "Listening… tap Stop when you're done.";
        mic.setAttribute("aria-pressed", "true");
        micLabel.textContent = "Stop";
        try { rec.start(); } catch (err) { rec.onend(); }
      });
      root.addEventListener("keydown", function (e) {
        if (e.key === "Escape" && rec) rec.stop();
      });
    }

    function clear() {
      while (out.firstChild) out.removeChild(out.firstChild);
      out.classList.remove("ak-bad");
    }
  }

  function el(tag, cls) {
    var e = document.createElement(tag);
    if (cls) e.className = cls;
    return e;
  }
  function p(text, cls) {
    var e = el("p", cls);
    e.textContent = text;
    return e;
  }
  function figure(label, value) {
    var d = el("div", "ak-figure");
    var s = el("span");
    s.textContent = label;
    var b = el("strong");
    b.textContent = value;
    d.appendChild(s);
    d.appendChild(b);
    return d;
  }
  function row(left, right) {
    var li = el("li");
    var a = el("span");
    a.textContent = left;
    var b = el("span", "num");
    b.textContent = right;
    li.appendChild(a);
    li.appendChild(b);
    return li;
  }
  function usd(cents) {
    return (cents / 100).toLocaleString("en-US", { style: "currency", currency: "USD" });
  }
})();
