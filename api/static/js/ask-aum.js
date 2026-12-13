(() => {
  if (document.querySelector("aum-guide")) return;
  const ai = document.currentScript.dataset.ai === "true";
  const mode = document.currentScript.dataset.mode;
  const host = document.createElement("aum-guide");
  document.body.append(host);
  const root = host.attachShadow({ mode: "open" });
  root.innerHTML = `<style>
 :host{all:initial;font:16px/1.45 system-ui;color:#153e36}
 *{box-sizing:border-box}
 button,textarea{font:inherit;color:inherit;border:1px solid #bbcfc8;border-radius:12px;background:white;padding:10px 14px}
 button{min-height:44px;cursor:pointer;font-weight:600;font-size:15px}
 button:hover{background:#e9f8ee}
 .primary{background:#105343;color:white;border:0}
 .primary:hover{background:#196852}
 #open{position:fixed;bottom:calc(88px + env(safe-area-inset-bottom));right:14px;z-index:9999;border-radius:24px;box-shadow:0 3px 14px #102d3430}
 dialog{width:min(390px,94vw);max-height:88dvh;overflow:auto;border:0;border-radius:22px;background:#fff;color:inherit;padding:18px;box-shadow:0 15px 50px #12231c38}
 dialog::backdrop{background:#0c292b55}
 header,footer{display:flex;align-items:center;justify-content:space-between;gap:6px;flex-wrap:wrap}
 strong{font-size:21px}
 p{margin:10px 0}
 textarea{width:100%;margin:8px 0;resize:vertical}
 small{display:block;color:#516660}
 a{color:#115846}
 #chat{max-height:26dvh;overflow:auto;overflow-wrap:anywhere}
 #chat p{background:#eef5f1;border-radius:14px;padding:10px;white-space:pre-wrap}
 #chat .user{background:#153e36;color:white;margin-left:22px}
 [hidden]{display:none}
 @media print{ :host{display:none} }
 </style>
 <button id="open" class="primary" aria-haspopup="dialog">✦ Ask Aum</button>
 <dialog aria-labelledby="title"><header><strong id="title">Ask Aum</strong><button id="close">Close</button></header>
 <p id="context"></p><small id="privacy">Local help. No form data is sent.</small>
 <div id="chat" role="log" aria-live="polite"></div>
 <form><textarea id="question" rows="2" maxlength="600" required aria-label="Question" placeholder="How can I get started?"></textarea>
 <footer><button type="button" id="tidy">Tidy text</button><button class="primary">Ask</button></footer></form>
 <div id="draft" hidden><textarea id="suggestion" rows="3" aria-label="Review suggestion"></textarea><button id="apply" class="primary">Use in field</button></div>
 </dialog>`;
  const get = (id) => root.getElementById(id),
    modal = root.querySelector("dialog"),
    open = get("open"),
    q = get("question");
  let field, original, controller;
  // Sit just above the feedback button instead of on top of it. Pages move
  // that button (sale bars, schedules), so measure it rather than guess.
  const place = () => {
    const fab = document.querySelector(".fb-fab");
    const box = fab && fab.getBoundingClientRect();
    open.style.bottom = box && box.height ? `${Math.round(innerHeight - box.top + 10)}px` : "";
  };
  addEventListener("resize", place);
  requestAnimationFrame(place);
  if (ai) {
    get("privacy").textContent =
      "Local help stays here. Ask Claude sends only your question to Anthropic. Leave out private details.";
    const send = document.createElement("button");
    send.type = "button";
    send.textContent = "Ask Claude";
    root.querySelector("footer").append(send);
    send.onclick = async () => {
      const question = q.value.trim();
      if (!question) return q.focus();
      controller?.abort();
      const call = (controller = new AbortController());
      const draft = !!canApply() && /^draft\s/i.test(question);
      say(question, true);
      q.value = "";
      get("draft").hidden = true;
      send.disabled = true;
      send.textContent = "Thinking…";
      try {
        const res = await fetch("/assistant/guide", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ question, draft }),
          signal: call.signal,
        });
        if (
          !res.ok ||
          !res.headers.get("Content-Type")?.startsWith("text/plain")
        )
          throw Error();
        const reply = await res.text();
        if (!call.signal.aborted) {
          if (draft) propose(reply);
          else say(reply);
        }
      } catch {
        if (!call.signal.aborted)
          say("Claude is unavailable. Try local help or return later.");
      } finally {
        send.disabled = false;
        send.textContent = "Ask Claude";
      }
    };
  }

  function eligible(el) {
    if (
      !el?.matches("textarea,input,select") ||
      el.matches(":disabled,[readonly],[hidden]") ||
      el.closest("[data-no-assistant]")
    )
      return false;
    if (
      el.tagName === "INPUT" &&
      ![
        "text",
        "search",
        "url",
        "tel",
        "email",
        "number",
        "date",
        "time",
        "datetime-local",
        "month",
        "week",
      ].includes(el.type)
    )
      return false;
    const meta = [
      el.id,
      el.name,
      el.autocomplete,
      el.placeholder,
      el.getAttribute("aria-label"),
      el.labels?.[0]?.textContent,
    ].join(" ");
    return !/passw|passcode|(?:^|[^a-z])pin(?:[^a-z]|$)|otp|one.time|credit|debit|card|cc-|cvv|cvc|security.code|secret|token|ssn|social.security|tax.?id|routing|bank|account.number|api.?key|verification/i.test(
      meta,
    );
  }
  function canApply() {
    return (
      field &&
      field.isConnected &&
      eligible(field) &&
      field.value === original &&
      field.tagName !== "SELECT"
    );
  }
  function focus(e) {
    if (e.target === host || modal.open) return;
    field = eligible(e.target) ? e.target : null;
    open.textContent = field ? "✦ Ask Aum · Field help" : "✦ Ask Aum";
    open.style.top = "";
    open.style.bottom = "";
    if (field) {
      const rect = field.getBoundingClientRect(),
        button = open.getBoundingClientRect();
      if (rect.bottom >= button.top && rect.top <= button.bottom) {
        open.style.top = "12px";
        open.style.bottom = "auto";
      }
    }
  }
  document.addEventListener("focusin", focus);
  document.addEventListener("pointerdown", (e) => {
    if (e.target !== host && !e.target.closest("label")) focus(e);
  });
  function say(text, user = false, link) {
    const p = document.createElement("p");
    p.textContent = text;
    if (user) p.className = "user";
    if (link) {
      const a = document.createElement("a");
      a.href = link[0];
      a.textContent = link[1];
      p.append(" ", a);
    }
    const log = get("chat");
    log.append(p);
    log.scrollTop = log.scrollHeight;
  }
  open.onclick = () => {
    if (!eligible(field) || !field.isConnected) field = null;
    original = field?.value;
    const name =
      field?.getAttribute("aria-label") ||
      field?.labels?.[0]?.textContent.trim().slice(0, 60) ||
      field?.placeholder ||
      field?.name ||
      "this field";
    get("context").textContent = field
      ? "Help with " + name
      : mode === "shop"
        ? "Shopping and checkout help"
        : "What would you like to do?";
    get("tidy").hidden =
      !canApply() || !["text", "textarea", "search"].includes(field.type);
    get("draft").hidden = true;
    get("chat").replaceChildren();
    q.value = "";
    q.placeholder = field
      ? "Ask about this field or draft a value"
      : "Ask about sales, products or getting started";
    if (ai && canApply())
      say("For an editable suggestion, start with “Draft” and tap Ask Claude.");
    if (field)
      say(
        field.tagName === "SELECT"
          ? "Choose one of the available options."
          : field.validationMessage ||
              "Review a suggested value before applying it. You control when the form is saved.",
      );
    modal.showModal();
    q.focus();
  };
  get("close").onclick = closeGuide;
  modal.oncancel = (event) => {
    event.preventDefault();
    closeGuide();
  };
  function closeGuide() {
    modal.close();
    controller?.abort();
    get("suggestion").value = "";
    get("draft").hidden = true;
    get("chat").replaceChildren();
    q.value = "";
    original = null;
    field = null;
    open.textContent = "✦ Ask Aum";
    open.style.top = "";
    open.style.bottom = "";
  };
  function propose(value) {
    if (!canApply())
      return say("Reopen Ask Aum on the field you want to edit.");
    get("suggestion").value = value;
    get("draft").hidden = false;
  }
  get("tidy").onclick = () => propose(original.trim().replace(/[ \t]+/g, " "));
  get("apply").onclick = () => {
    if (!canApply()) return say("The field changed. Close and reopen Ask Aum.");
    const test = field.cloneNode(false),
      value = get("suggestion").value;
    test.value = value;
    if (
      !value.trim() ||
      !test.value ||
      !test.checkValidity() ||
      (field.maxLength >= 0 && value.length > field.maxLength)
    )
      return say("Check the format and length before applying.");
    const target = field;
    closeGuide();
    target.value = test.value;
    target.dispatchEvent(new Event("input", { bubbles: true }));
    target.focus();
  };
  root.querySelector("form").onsubmit = async (e) => {
    e.preventDefault();
    const text = q.value.trim();
    if (!text) return;
    controller?.abort();
    get("draft").hidden = true;
    q.value = "";
    say(text, true);
    if (/^use |^enter /i.test(text) && canApply())
      return propose(text.replace(/^\S+\s+/, ""));
    if (mode === "shop")
      return say(
        "Choose an item and quantity, review the cart, then follow the checkout instructions. For changes to an existing order, contact the shop directly.",
      );
    if (mode === "workspace") {
      if (/sale|order/i.test(text))
        return say(
          "Review products and quantities before saving a sale.",
          false,
          ["/addorder", "New order"],
        );
      if (/inventory|product|stock/i.test(text))
        return say("Check your catalog and available stock.", false, [
          "/products",
          "Products",
        ]);
      if (/profit|revenue|balance/i.test(text))
        return say(
          "Owners and admins can check current figures under Ask Aum.",
          false,
          ["/dashboard#ask-aum", "Dashboard"],
        );
    }
    if (/profit|margin/i.test(text))
      return say("Estimate margin from your selling price and cost.", false, [
        "/tools/profit-margin-calculator",
        "Margin calculator",
      ]);
    if (/plan|start/i.test(text))
      return say("Outline your business and build a plan.", false, [
        "/tools/business-plan-generator",
        "Business plan",
      ]);
    if (/who|industr|business/i.test(text))
      return say("Explore examples by business type.", false, [
        "/for",
        "Who AumKeeper helps",
      ]);
    if (canApply())
      return say(
        "Type “Use ” followed by a value to preview it here. No form will be submitted.",
      );
    say("Find setup instructions and answers about AumKeeper.", false, [
      "/help",
      "Help center",
    ]);
  };
})();
