// Aum on the dashboard: the command bar (#570, #604). See partials/assistant_bar.html.
// Server answers are rendered with textContent only, never as HTML.
(function () {
  "use strict";
  // money writes an amount in the business's currency, named on
  // <html data-currency…> (#1334). It returns null for US dollars, where the
  // page names none, so the code below keeps writing dollars as before.
  const money = (() => {
    const d = document.documentElement.dataset;
    if (!d.currency) return null;
    const sym = d.currencySymbol || d.currency + " ", lakh = "currencyLakh" in d;
    const places = d.currencyDecimals ? +d.currencyDecimals : 2;
    const group = i => lakh && i.length > 3 ? i.slice(0, -3).replace(/\B(?=(\d{2})+(?!\d))/g, ",") + "," + i.slice(-3) : i.replace(/\B(?=(\d{3})+(?!\d))/g, ",");
    return (v, most) => {
      let [i, f = ""] = Math.abs(v).toFixed(Math.max(places, most || 0)).split(".");
      while (f.length > places && f.endsWith("0")) f = f.slice(0, -1);
      return (v < 0 ? "-" : "") + sym + group(i) + (f ? "." + f : "");
    };
  })();
  // symbol is what goes before a cost sent back as invoice text (#1342).
  const symbol = document.documentElement.dataset.currencySymbol || "$";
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
    var lastInvoice = "";
    var photoInvoice = null; // what the invoice photo said besides its lines (#1733)
    var sent = null; // the last command's body and Idempotency-Key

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
    // On phones, keep the box above the keyboard, and Send clear of the
    // bottom menu: a tap meant for Send would open another page and lose the
    // words (#1580). The dashboard's scroll-padding keeps room for the menu.
    // Someone who has moved on by then keeps their place: a page that jumps
    // as they tap makes the tap miss.
    input.addEventListener("focus", function () {
      setTimeout(function () {
        if (document.activeElement !== input) return;
        input.scrollIntoView({ block: "center", behavior: "auto" });
        send.scrollIntoView({ block: "nearest", behavior: "auto" });
      }, 300);
    });
    root.querySelectorAll("[data-example]").forEach(function (b) {
      b.addEventListener("click", function () {
        input.value = b.getAttribute("data-example");
        input.focus();
      });
    });
    setupDictation();
    setupInvoicePhoto();

    // Invoice photo (#566, #570): the photo is read into editable lines
    // shown beside the picture. Nothing is recorded: "Use these lines"
    // sends the corrected lines through the command bar, which only
    // proposes a draft. The picture stays in this page; the server keeps
    // no copy.
    function setupInvoicePhoto() {
      var btn = root.querySelector(".ak-photo");
      var file = root.querySelector(".ak-photo-file");
      if (!btn || !file) return;
      var photoURL = "";
      btn.addEventListener("click", function () { if (!busy) file.click(); });
      file.addEventListener("change", function () {
        var f = file.files && file.files[0];
        file.value = "";
        if (!f || busy) return;
        if (photoURL) URL.revokeObjectURL(photoURL);
        photoURL = URL.createObjectURL(f);
        read(f, photoURL);
      });

      function read(f, url) {
        busy = true;
        btn.disabled = true;
        send.disabled = true;
        clear();
        out.appendChild(p("Reading the invoice… this can take up to half a minute."));
        var body = new FormData();
        body.append("image", f);
        var ctl = window.AbortController ? new AbortController() : null;
        var timer = setTimeout(function () { if (ctl) ctl.abort(); }, 50000);
        fetch(btn.getAttribute("data-photo-endpoint"), {
          method: "POST",
          credentials: "same-origin",
          headers: { "Accept": "application/json" },
          body: body,
          signal: ctl ? ctl.signal : undefined
        }).then(function (res) {
          if (res.status === 429) return { message: "Too many requests at once. Wait a minute, then try again.", retry: true };
          return res.json().catch(function () { return { message: "Something went wrong on our side. Nothing was changed; try again.", retry: true, retake: true }; });
        }, function () {
          return { message: "No connection, or it took too long. Nothing was changed; try again.", retry: true, retake: true };
        }).then(function (r) {
          clear();
          if (r.draft) review(r, url);
          else failed(r, f, url);
        }).finally(function () {
          clearTimeout(timer);
          busy = false;
          btn.disabled = false;
          send.disabled = false;
        });
      }

      function failed(r, f, url) {
        out.classList.add("ak-bad");
        out.appendChild(p(r.message || "That photo could not be read.", "ak-msg"));
        out.appendChild(preview(url));
        var acts = el("div", "ak-actions");
        if (r.retry) {
          var again = button("Try again", "ak-btn");
          again.addEventListener("click", function () { read(f, url); });
          acts.appendChild(again);
        }
        var retake = button("Retake photo", r.retry ? "ak-btn" : "ak-btn ak-send");
        retake.addEventListener("click", function () { file.click(); });
        acts.appendChild(retake);
        out.appendChild(acts);
        out.focus();
      }

      function preview(url) {
        var fig = el("figure", "ak-photo-preview");
        var img = el("img");
        img.src = url;
        img.alt = "Your invoice photo";
        fig.appendChild(img);
        return fig;
      }

      function review(r, url) {
        var d = r.draft;
        out.appendChild(p(r.message, "ak-msg"));
        (d.problems || []).forEach(function (m) { out.appendChild(p(m, "ak-missing")); });
        var wrap = el("div", "ak-photo-review");
        wrap.appendChild(preview(url));
        var form = el("form", "ak-photo-form");
        form.noValidate = true;
        var unsure = d.uncertain || [];
        var supplier = field(form, "Supplier", "text", d.supplier, unsure.indexOf("supplier") >= 0);
        var number = field(form, "Invoice number", "text", d.invoice_number, unsure.indexOf("invoice_number") >= 0);
        var rows = [];
        var table = el("table", "ak-photo-lines");
        var head = el("tr");
        ["Item", "Qty", "Per case", "Unit cost", "Line total"].forEach(function (h) {
          var th = el("th");
          th.scope = "col";
          th.textContent = h;
          head.appendChild(th);
        });
        var thead = el("thead");
        thead.appendChild(head);
        table.appendChild(thead);
        var tbody = el("tbody");
        d.lines.forEach(function (l, i) {
          var u = l.uncertain || [];
          var tr = el("tr");
          var n = "Line " + (i + 1) + " ";
          rows.push({
            desc: cell(tr, n + "item", "text", l.description, u.indexOf("description") >= 0),
            qty: cell(tr, n + "quantity", "number", l.quantity || "", u.indexOf("quantity") >= 0),
            pack: cell(tr, n + "units per case", "number", l.pack_size || "", u.indexOf("pack_size") >= 0),
            cost: cell(tr, n + "unit cost", "text", dollars(l.unit_cost), u.indexOf("unit_cost") >= 0),
            total: cell(tr, n + "line total", "text", dollars(l.line_total), u.indexOf("line_total") >= 0)
          });
          tbody.appendChild(tr);
        });
        table.appendChild(tbody);
        var scroll = el("div", "ak-photo-scroll");
        scroll.appendChild(table);
        form.appendChild(scroll);
        var totals = [];
        if (d.subtotal != null) totals.push("Subtotal " + usd(d.subtotal));
        if (d.total != null) totals.push("Total " + usd(d.total));
        if (totals.length) form.appendChild(p("Printed: " + totals.join(" · "), unsure.indexOf("subtotal") >= 0 || unsure.indexOf("total") >= 0 ? "ak-note ak-uncertain-text" : "ak-note"));
        var msg = p("", "ak-missing");
        msg.hidden = true;
        form.appendChild(msg);
        var acts = el("div", "ak-actions");
        var use = button("Use these lines", "ak-btn ak-send");
        use.type = "submit";
        var retake = button("Retake photo", "ak-btn");
        retake.addEventListener("click", function () { file.click(); });
        acts.appendChild(use);
        acts.appendChild(retake);
        form.appendChild(acts);
        form.addEventListener("submit", function (e) {
          e.preventDefault();
          var lines = [];
          var bad = "";
          rows.forEach(function (row, i) {
            var desc = row.desc.value.trim();
            var qty = parseInt(row.qty.value, 10);
            var cost = typedCost(row.cost.value);
            if (!desc && !row.qty.value && !cost) return; // cleared line
            if (!desc || !(qty > 0) || !/^\d+(\.\d{1,2})?$/.test(cost)) {
              if (!bad) bad = "Line " + (i + 1) + " needs an item, a quantity and a unit cost like 6.50.";
              return;
            }
            var pack = parseInt(row.pack.value, 10);
            lines.push(desc + (pack > 0 ? " (case of " + pack + ")" : "") + " | qty " + qty + " | unit cost " + symbol + cost);
          });
          if (!bad && !lines.length) bad = "Add at least one line.";
          msg.hidden = !bad;
          msg.textContent = bad;
          if (bad) return;
          var text = "Supplier: " + supplier.value.trim() + "\nInvoice number: " + number.value.trim() + "\n" + lines.join("\n");
          // A total that could not be read clearly is asked for, not passed on.
          photoInvoice = { text: text, number: number.value.trim(), total: unsure.indexOf("total") >= 0 ? "" : dollars(d.total) };
          submit(text);
        });
        wrap.appendChild(form);
        out.appendChild(wrap);
        out.focus();
      }

      function field(form, label, type, value, unsure) {
        var id = "ak-photo-" + label.toLowerCase().replace(/\W+/g, "-");
        var l = el("label", "ak-label");
        l.htmlFor = id;
        l.textContent = label + (unsure ? " (check)" : "");
        var i = el("input", "ak-input" + (unsure ? " ak-uncertain" : ""));
        i.id = id;
        i.type = type;
        i.value = value || "";
        form.appendChild(l);
        form.appendChild(i);
        return i;
      }

      function cell(tr, label, type, value, unsure) {
        var td = el("td");
        var i = el("input", "ak-input" + (unsure ? " ak-uncertain" : ""));
        i.type = type;
        if (type === "number") { i.min = "0"; i.step = "1"; i.inputMode = "numeric"; }
        else if (/cost|total/.test(label)) i.inputMode = "decimal";
        i.value = value === undefined || value === null ? "" : value;
        i.setAttribute("aria-label", label + (unsure ? " (check against the photo)" : ""));
        td.appendChild(i);
        tr.appendChild(td);
        return i;
      }

      function dollars(cents) {
        return cents == null ? "" : (cents / 100).toFixed(2);
      }
    }
    // Aum's floating button links here to review a sale draft (#604).
    var draftID = new URLSearchParams(location.search).get("draft");
    if (endpoint === "/assistant/command" && /^\d+$/.test(draftID || "")) {
      fetch("/assistant/drafts/" + draftID, { credentials: "same-origin", headers: { "Accept": "application/json" } })
        .then(function (res) { return res.json(); })
        .then(show, function () { show({ kind: "error", message: "That draft could not be loaded." }); });
      root.scrollIntoView({ block: "start" });
    }

    // submit sends the text box. invoiceText, when given, is a corrected
    // invoice from a photo (#566); it is sent as data beside the words.
    // retry is Try again: the same command keeps its key, so the server
    // does not ask the model twice (#1577). Every Send gets a new key.
    function submit(invoiceText, retry) {
      var text = input.value.trim();
      if (typeof invoiceText !== "string") invoiceText = "";
      lastInvoice = invoiceText;
      if (busy || holdTimer) return; // holdTimer: provider asked us to wait (#959)
      if (!text && !invoiceText) {
        show({ kind: "clarify", message: "Type or say what you need first." });
        input.focus();
        return;
      }
      busy = true;
      send.disabled = true;
      send.textContent = "Working…";
      clear();
      out.appendChild(p("Working on it…"));
      var body = JSON.stringify(invoiceText ? { text: text, invoice_text: invoiceText } : { text: text });
      if (!retry || !sent || sent.body !== body) sent = { body: body, key: newKey() };
      var ctl = window.AbortController ? new AbortController() : null;
      var timer = setTimeout(function () { if (ctl) ctl.abort(); }, 30000);
      fetch(endpoint, {
        method: "POST",
        credentials: "same-origin",
        headers: { "Content-Type": "application/json", "Accept": "application/json", "Idempotency-Key": sent.key },
        body: body,
        signal: ctl ? ctl.signal : undefined
      }).then(function (res) {
        if (res.status === 429) {
          return { kind: "error", retry: true, message: "Too many requests at once. Wait a minute, then try again." };
        }
        // A sign-in that ended is redirected to a page (#906): say so
        // rather than blame a fault, and offer no Try again that would fail.
        if (res.redirected) {
          return { kind: "error", message: "Your sign-in has ended. Reload the page and sign in again; your words are still here." };
        }
        var fault = { kind: "error", retry: true, message: "Something went wrong on our side. Your words are still here; try again." };
        // Never show a raw error, or nothing at all (#906).
        return res.json().then(function (r) {
          return r && r.kind && (r.message || r.kind !== "error") ? r : fault;
        }, function () { return fault; });
      }, function () {
        return { kind: "error", retry: true, message: "No connection, or it took too long. Your words are still here; try again." };
      }).then(function (result) {
        show(result);
        return result;
      }).finally(function () {
        clearTimeout(timer);
        busy = false;
        send.disabled = false;
        send.textContent = "Send";
      }).then(function (result) {
        // The provider is busy (#959): keep Send and Try again off until
        // the wait it asked for has passed.
        if (result && result.retry_after > 0) hold(result.retry_after);
      });
    }

    var holdTimer = null;
    function hold(seconds) {
      var left = Math.min(Math.ceil(seconds), 60);
      var again = out.querySelector(".ak-again");
      clearInterval(holdTimer);
      function tick() {
        if (left <= 0) {
          clearInterval(holdTimer);
          holdTimer = null;
          if (!busy) { send.disabled = false; send.textContent = "Send"; }
          if (again) { again.disabled = false; again.textContent = "Try again"; }
          return;
        }
        send.disabled = true;
        send.textContent = "Wait " + left + " s";
        if (again) { again.disabled = true; again.textContent = "Try again in " + left + " s"; }
        left--;
      }
      tick();
      holdTimer = setInterval(tick, 1000);
    }

    function show(r) {
      clear();
      var bad = r.kind === "error" || r.kind === "denied";
      out.classList.toggle("ak-bad", bad);
      out.appendChild(p(r.message || "", "ak-msg"));
      if (r.kind === "profit_answer" && r.profit) profit(r.profit);
      if (r.draft) review(r.draft);
      else if (r.kind === "sale_draft" && r.sale) sale(r.sale);
      if (r.kind === "invoice_draft" && r.invoice) invoice(r.invoice);
      links(r.links);
      if (r.retry) {
        var again = document.createElement("button");
        again.type = "button";
        again.className = "ak-btn ak-again";
        again.textContent = "Try again";
        again.addEventListener("click", function () { if (!holdTimer) submit(lastInvoice, true); });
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

    // review shows a saved sale draft (#569): edit quantities and payment,
    // refresh server totals, then confirm or cancel. Confirm stays off
    // while edits are not yet priced by the server.
    function review(d) {
      if (d.status === "posted") {
        if (d.customer) out.appendChild(p("Saved as a walk-in sale. It isn't on " + d.customer + "'s record.", "ak-note"));
        if (d.order_href && d.order_href.charAt(0) === "/") {
          var a = document.createElement("a");
          a.href = d.order_href;
          a.textContent = "View the sale";
          var nav = el("div", "ak-links");
          nav.appendChild(a);
          out.appendChild(nav);
        }
        return;
      }
      if (d.status === "cancelled") return;
      var form = el("div", "ak-review");
      var ul = el("ul", "ak-lines");
      var qtys = [];
      d.lines.forEach(function (l, i) {
        var li = el("li", "ak-line");
        var name = el("span", "ak-line-name");
        name.textContent = l.name + " · " + usd(l.unit) + " each";
        var stockNote = el("span", "ak-note");
        stockNote.textContent = "Stock " + l.stock_before + " → " + l.stock_after;
        name.appendChild(document.createElement("br"));
        name.appendChild(stockNote);
        var lab = el("label", "ak-qty");
        var hid = el("span", "ak-sr");
        hid.textContent = "Quantity of " + l.name;
        var q = document.createElement("input");
        q.type = "number"; q.min = "0"; q.max = "10000"; q.step = "1"; q.inputMode = "numeric";
        q.value = l.quantity; q.className = "ak-qty-input";
        q.addEventListener("input", dirty);
        qtys.push({ id: l.product_id, input: q });
        lab.appendChild(hid);
        lab.appendChild(q);
        var net = el("span", "num");
        net.textContent = usd(l.net);
        li.appendChild(name);
        li.appendChild(lab);
        li.appendChild(net);
        ul.appendChild(li);
      });
      form.appendChild(ul);

      var payLab = el("label", "ak-label");
      payLab.textContent = "Paid by";
      var pay = document.createElement("select");
      pay.className = "ak-input";
      pay.id = "ak-pay-" + d.id;
      payLab.htmlFor = pay.id;
      [""].concat(d.payments || []).forEach(function (k) {
        var o = document.createElement("option");
        o.value = k;
        o.textContent = k ? k.charAt(0).toUpperCase() + k.slice(1) : "Choose how they paid";
        if (k === d.payment) o.selected = true;
        pay.appendChild(o);
      });
      pay.addEventListener("change", dirty);
      form.appendChild(payLab);
      form.appendChild(pay);

      // Sales recorded here are walk-in sales at retail prices (#571). When
      // the person named a customer, say so before they confirm.
      if (d.customer) {
        var walkIn = p("This will be a walk-in sale at your regular prices. It won't be on " + d.customer + "'s record. To sell to them by name, use ", "ak-note ak-walk-in");
        var byName = document.createElement("a");
        byName.href = "/addorder";
        byName.textContent = "New sale";
        byName.style.textDecoration = "underline";
        walkIn.appendChild(byName);
        walkIn.appendChild(document.createTextNode("."));
        form.appendChild(walkIn);
      }

      var totals = el("ul", "ak-lines ak-totals");
      totals.appendChild(row("Subtotal", usd(d.subtotal)));
      // Tax inside the prices (#1339) is not a line to add up: it is a
      // note under the total. The server sends a tax name when there is one.
      var taxName = d.tax_name || "Sales tax";
      if (d.tax && !d.tax_included) totals.appendChild(row(taxName, usd(d.tax)));
      totals.appendChild(row("Total", usd(d.total)));
      form.appendChild(totals);
      if (d.tax && d.tax_included) form.appendChild(p("Includes " + taxName + " " + usd(d.tax), "ak-note"));
      (d.missing || []).forEach(function (m) { form.appendChild(p(m, "ak-missing")); });

      var acts = el("div", "ak-actions");
      var update = button("Update totals", "ak-btn");
      update.hidden = true;
      var confirm = button("Record sale · " + usd(d.total), "ak-btn ak-send");
      confirm.disabled = !d.can_confirm;
      var cancel = button("Cancel draft", "ak-btn");
      acts.appendChild(update);
      acts.appendChild(confirm);
      acts.appendChild(cancel);
      form.appendChild(acts);
      out.appendChild(form);

      function dirty() {
        update.hidden = false;
        confirm.disabled = true;
        confirm.textContent = "Update totals first";
      }
      update.addEventListener("click", function () {
        post(d.id, "", {
          version: d.version, payment: pay.value, customer: d.customer || "",
          lines: qtys.map(function (x) { return { product_id: x.id, name: "", quantity: parseInt(x.input.value, 10) || 0 }; })
        }, update, "Updating…");
      });
      confirm.addEventListener("click", function () { post(d.id, "/confirm", { version: d.version, quote: d.quote }, confirm, "Recording…"); });
      cancel.addEventListener("click", function () { post(d.id, "/cancel", { version: d.version }, cancel, "Cancelling…"); });
    }

    function post(id, action, body, btn, working) {
      if (busy) return;
      busy = true;
      out.querySelectorAll("button, input, select").forEach(function (x) { x.disabled = true; });
      btn.textContent = working;
      fetch("/assistant/drafts/" + id + action, {
        method: "POST", credentials: "same-origin",
        headers: { "Content-Type": "application/json", "Accept": "application/json" },
        body: JSON.stringify(body)
      }).then(function (res) {
        return res.json().catch(function () { return null; });
      }, function () { return null; }).then(function (r) {
        busy = false;
        if (!r) {
          // The sale may or may not have gone through; confirming again is
          // safe because the server places it at most once.
          var keep = out.querySelector(".ak-review");
          out.querySelectorAll("button, input, select").forEach(function (x) { x.disabled = false; });
          btn.textContent = "Try again";
          if (keep) keep.insertBefore(p("No connection. Nothing will be recorded twice; try again.", "ak-missing"), keep.firstChild);
          return;
        }
        show(r);
      });
    }

    function button(text, cls) {
      var b = document.createElement("button");
      b.type = "button";
      b.className = cls;
      b.textContent = text;
      return b;
    }

    // A supplier invoice read into lines and matched to the catalog (#572).
    // Each line shows what was printed, the product it matched, the single
    // units it would add and the cost and margin before and after. Lines to
    // check say so in words. Nothing is received from here.
    function invoice(inv) {
      if (inv.supplier) out.appendChild(p("Supplier: " + inv.supplier, "ak-note"));
      var ul = el("ul", "ak-lines");
      inv.lines.forEach(function (l) {
        var li = el("li", "ak-stack");
        var head = el("div", "ak-row");
        var desc = el("span");
        desc.textContent = l.description;
        var cost = el("span", "num");
        cost.textContent = l.quantity + " × " + usd(Math.round(l.unit_cost * 100)) + (l.units_per_case > 1 ? " per case of " + l.units_per_case : "");
        head.appendChild(desc);
        head.appendChild(cost);
        li.appendChild(head);
        var m = l.match;
        if (m) {
          var parts = [m.name + (m.pack ? " (" + m.pack + ")" : ""), m.units + (m.units === 1 ? " unit" : " units")];
          parts.push("unit cost " + (typeof m.old_unit_cost === "number" ? unitCost(m.old_unit_cost) : "not set") + " → " + unitCost(m.new_unit_cost));
          if (typeof m.new_margin === "number") {
            parts.push("margin " + (typeof m.old_margin === "number" ? m.old_margin + "%" : "not known") + " → " + m.new_margin + "%");
          }
          li.appendChild(p(parts.join(" · "), "ak-note"));
        }
        if (l.check) li.appendChild(p("Check: " + l.check, "ak-uncertain-text"));
        ul.appendChild(li);
      });
      out.appendChild(ul);
      out.appendChild(p("Nothing has been received yet, and no cost has changed.", "ak-note"));
      buy(inv);
    }

    // buy offers the matched lines to the purchase form (#1733), which opens
    // filled in for the owner to check and confirm. Lines without one product
    // go along by name only, so the form can list them, and so do lines whose
    // cost is not below the price: often a case read as one unit. Only the real command
    // bar has it, not the practice shop.
    function buy(inv) {
      function fits(l) { return l.match && (l.match.flags || []).indexOf("below_cost") < 0; }
      if (endpoint !== "/assistant/command" || !inv.lines.some(fits)) return;
      var form = el("form", "ak-actions");
      form.method = "post";
      form.action = "/purchasing/buy";
      function add(name, value) {
        var i = el("input");
        i.type = "hidden";
        i.name = name;
        i.value = value;
        form.appendChild(i);
      }
      // POST forms name the page's business (#841); this one is made here.
      var bound = document.querySelector("script[data-business]");
      if (bound) add("_business", bound.getAttribute("data-business"));
      add("action", "open");
      add("from", "invoice");
      add("supplierName", inv.supplier || "");
      var read = photoInvoice && photoInvoice.text === lastInvoice ? photoInvoice : null;
      add("invoice", read ? read.number : "");
      add("total", read ? read.total : "");
      inv.lines.forEach(function (l) {
        if (!fits(l)) { add("left", l.description); return; }
        add("product", l.match.product_id);
        // A case goes along as the invoice has it, never as units at a
        // rounded cost (#1743).
        var byCase = l.units_per_case > 1;
        add("units", byCase ? l.quantity : l.match.units);
        add("caseUnits", byCase ? l.units_per_case : "");
        add("cost", (byCase ? l.unit_cost : l.match.new_unit_cost).toFixed(4));
      });
      var go = button("Receive these and record the bill", "ak-btn ak-send");
      go.type = "submit";
      form.appendChild(go);
      out.appendChild(form);
      out.appendChild(p("Opens a form filled in with these lines. You check it before anything is recorded.", "ak-note"));
    }

    // unitCost shows a cost per single unit: cents, or up to four decimals
    // when a case does not divide evenly.
    function unitCost(dollars) {
      if (money) return money(dollars, 4);
      return dollars.toLocaleString("en-US", { style: "currency", currency: "USD", minimumFractionDigits: 2, maximumFractionDigits: 4 });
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

  function newKey() {
    var b = new Uint8Array(16);
    window.crypto.getRandomValues(b);
    return "bar-" + Array.prototype.map.call(b, function (n) { return (n + 256).toString(16).slice(1); }).join("");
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
    if (money) return money(cents / 100);
    return (cents / 100).toLocaleString("en-US", { style: "currency", currency: "USD" });
  }
  // typedCost takes commas, spaces and the business's own symbol off a cost
  // (#1342). Another currency's symbol stays, so the line is refused, not
  // relabelled. A US dollar page (no data-currency) reads it as it always
  // has, with every "$" taken out, so "6.50$" still counts.
  function typedCost(text) {
    if (!money) return text.replace(/[$,\s]/g, "");
    var cost = text.replace(/[,\s]/g, "");
    var own = symbol.trim();
    if (cost.toLowerCase().indexOf(own.toLowerCase()) === 0) {
      cost = cost.slice(own.length);
      if (own !== "$") cost = cost.replace(/^\./, "");
    }
    return cost;
  }
})();
