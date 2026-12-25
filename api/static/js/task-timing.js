// Task timing bar for Operation Aum Direct (#1224). Shows only while a
// consented session is on (the ak_measure cookie, set on /measure). It
// counts taps and error messages while a task runs and posts the numbers
// when the task is finished or given up. It never reads what is typed,
// the page address or the page content.
(function () {
  "use strict";
  var m = /(?:^|;\s*)ak_measure=(P\d{1,3})(?:;|$)/.exec(document.cookie);
  if (!m) return;
  var KEY = "ak_task_run";
  var TASKS = [
    ["change-price", "Change a price"],
    ["fix-name", "Fix a product name"],
    ["replace-photo", "Replace a product photo"],
    ["hide-sold-out", "Hide a sold-out item"],
    ["add-with-camera", "Add a product with the camera"],
    ["change-headline", "Change the store headline"],
    ["undo-change", "Undo a mistaken change"],
    ["find-reorder", "Find what to reorder, and how many"],
    ["find-loss", "Find a product that loses money"],
    ["review-week", "Say how last week went against the week before"],
    ["plan-tomorrow", "List what needs doing tomorrow"]
  ];
  function label(key) {
    for (var i = 0; i < TASKS.length; i++) if (TASKS[i][0] === key) return TASKS[i][1];
    return key;
  }
  function load() {
    try { return JSON.parse(sessionStorage.getItem(KEY) || "null"); } catch (e) { return null; }
  }
  function save(run) {
    if (run) sessionStorage.setItem(KEY, JSON.stringify(run)); else sessionStorage.removeItem(KEY);
  }

  var style = document.createElement("style");
  style.textContent =
    ".tt-bar{position:fixed;left:8px;bottom:calc(8px + env(safe-area-inset-bottom,0px));z-index:40;display:flex;flex-wrap:wrap;gap:6px;align-items:center;" +
    "max-width:calc(100vw - 96px);padding:6px 8px;border-radius:12px;background:var(--surface,#fff);color:var(--text,#111);" +
    "box-shadow:0 4px 16px rgba(0,0,0,.2);font:14px/1.3 system-ui,sans-serif}" +
    ".tt-bar select,.tt-bar button{font:inherit;min-height:44px;min-width:44px;padding:0 10px;border-radius:8px}" +
    ".tt-bar .tt-now{font-weight:600}" +
    "@media print{.tt-bar{display:none}}";
  document.head.appendChild(style);

  var bar = document.createElement("div");
  bar.className = "tt-bar";
  bar.setAttribute("role", "region");
  bar.setAttribute("aria-label", "Task timing");
  document.body.appendChild(bar);

  function el(tag, attrs, text) {
    var e = document.createElement(tag);
    for (var k in attrs) e.setAttribute(k, attrs[k]);
    if (text) e.textContent = text;
    return e;
  }

  function post(run, outcome) {
    var body = new URLSearchParams({
      task: run.task, method: run.method, attempt: String(run.attempt), outcome: outcome,
      duration_ms: String(Math.max(0, Math.min(3600000, Date.now() - run.start))),
      taps: String(run.taps), errors: String(run.errors)
    });
    return fetch("/measure/record", { method: "POST", body: body, credentials: "same-origin" });
  }

  function render() {
    bar.textContent = "";
    var run = load();
    if (!run) {
      var task = el("select", { "aria-label": "Task" });
      TASKS.forEach(function (t) { task.appendChild(el("option", { value: t[0] }, t[1])); });
      var attempt = el("select", { "aria-label": "Attempt" });
      attempt.appendChild(el("option", { value: "1" }, "1st try"));
      attempt.appendChild(el("option", { value: "2" }, "2nd try"));
      // Only these tasks have a new way to do them: What to do next and Your brief.
      var way = el("select", { "aria-label": "Way" });
      way.appendChild(el("option", { value: "dashboard" }, "Usual way"));
      way.appendChild(el("option", { value: "direct" }, "New pages"));
      function twoWays() { return ["find-reorder", "find-loss", "review-week", "plan-tomorrow"].indexOf(task.value) >= 0; }
      function showWay() { way.hidden = !twoWays(); }
      task.addEventListener("change", showWay);
      showWay();
      var start = el("button", { type: "button" }, "Start");
      start.addEventListener("click", function () {
        save({ task: task.value, attempt: Number(attempt.value), method: twoWays() ? way.value : "dashboard", start: Date.now(), taps: 0, errors: 0 });
        render();
      });
      bar.append(task, way, attempt, start);
      return;
    }
    var now = el("span", { "class": "tt-now", role: "status" }, "Timing: " + label(run.task));
    var done = el("button", { type: "button" }, "Done");
    var giveUp = el("button", { type: "button" }, "Give up");
    function finish(outcome) {
      var r = load();
      if (!r) return render();
      done.disabled = giveUp.disabled = true;
      post(r, outcome).then(function (res) {
        if (!res.ok) throw new Error(String(res.status));
        save(null);
        render();
      }).catch(function () {
        done.disabled = giveUp.disabled = false;
        now.textContent = "Couldn't save. Try again.";
      });
    }
    done.addEventListener("click", function () { finish("finished"); });
    giveUp.addEventListener("click", function () { finish("abandoned"); });
    bar.append(now, done, giveUp);
  }

  // Taps and clicks outside the bar count while a task runs.
  document.addEventListener("pointerdown", function (e) {
    if (bar.contains(e.target)) return;
    var run = load();
    if (run) { run.taps++; save(run); }
  }, true);

  // An error message is an element marked invalid or an alert that
  // appears while a task runs, including on a page loaded mid-task.
  function isError(n) {
    return n.nodeType === 1 && !bar.contains(n) &&
      (n.getAttribute("aria-invalid") === "true" || n.getAttribute("role") === "alert");
  }
  function countErrors(n) {
    if (!n || n.nodeType !== 1) return 0;
    var c = isError(n) ? 1 : 0;
    return c + n.querySelectorAll('[aria-invalid="true"],[role="alert"]').length;
  }
  var initial = load();
  if (initial) {
    var found = countErrors(document.body);
    if (found) { initial.errors += found; save(initial); }
  }
  new MutationObserver(function (list) {
    var run = load();
    if (!run) return;
    var add = 0;
    list.forEach(function (mu) {
      if (mu.type === "attributes") { if (isError(mu.target)) add++; return; }
      mu.addedNodes.forEach(function (n) { add += countErrors(n); });
    });
    if (add) { run.errors += add; save(run); }
  }).observe(document.body, { childList: true, subtree: true, attributes: true, attributeFilter: ["aria-invalid", "role"] });

  render();
})();
