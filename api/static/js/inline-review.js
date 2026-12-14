/* Inline review for money and stock decisions (issue 608).

   A form marked data-review="<what will happen>" is not sent on the first
   press. Instead its buttons give way to a short review inside the page:
   the exact effect in words, Keep it, and Confirm. Nothing is sent until
   Confirm. Optional attributes:
     data-review-confirm="Void invoice"   label for the Confirm button
     data-review-tone="danger"            can't be undone: Confirm is
                                          outlined in the problem colour
   Styles: /static/css/inline-review.css. Loaded on every app page by the
   app_meta partial. */
(function () {
  "use strict";

  function close(form, focus) {
    var box = form.querySelector(":scope > .review");
    if (box) box.remove();
    form.classList.remove("reviewing");
    if (focus && form._reviewSubmitter) form._reviewSubmitter.focus();
  }

  function open(form, submitter) {
    if (form.querySelector(":scope > .review")) return;
    form._reviewSubmitter = submitter || null;
    var danger = form.dataset.reviewTone === "danger";
    var id = "review-" + Math.random().toString(36).slice(2);

    var box = document.createElement("div");
    box.className = "review" + (danger ? " danger" : "");
    box.setAttribute("role", "group");
    box.setAttribute("aria-labelledby", id);

    var text = document.createElement("p");
    text.className = "review-text";
    text.id = id;
    text.tabIndex = -1;
    text.textContent = form.dataset.review;

    var actions = document.createElement("div");
    actions.className = "review-actions";
    var keep = document.createElement("button");
    keep.type = "button";
    keep.className = "review-no";
    keep.textContent = "Keep it";
    var ok = document.createElement("button");
    ok.type = "button";
    ok.className = "review-ok";
    ok.textContent = form.dataset.reviewConfirm || "Confirm";
    actions.append(keep, ok);
    box.append(text, actions);

    var openedAt = Date.now();
    keep.addEventListener("click", function () { close(form, true); });
    ok.addEventListener("click", function () {
      // A quick double press on the original button must not confirm.
      if (Date.now() - openedAt < 400) return;
      ok.disabled = true;
      keep.disabled = true;
      form.dataset.reviewed = "1";
      var s = form._reviewSubmitter;
      if (form.requestSubmit) {
        if (s && s.form === form) form.requestSubmit(s); else form.requestSubmit();
      } else {
        if (s && s.name) {
          var h = document.createElement("input");
          h.type = "hidden"; h.name = s.name; h.value = s.value;
          form.append(h);
        }
        form.submit();
      }
    });
    box.addEventListener("keydown", function (e) {
      if (e.key === "Escape") { e.preventDefault(); close(form, true); }
    });

    form.classList.add("reviewing");
    form.append(box);
    text.focus();
  }

  // Capture phase, so the review runs before any page handler.
  document.addEventListener("submit", function (e) {
    var form = e.target;
    if (!(form instanceof HTMLFormElement) || !form.hasAttribute("data-review")) return;
    if (form.dataset.reviewed === "1") { delete form.dataset.reviewed; return; }
    e.preventDefault();
    e.stopImmediatePropagation();
    open(form, e.submitter);
  }, true);
})();
