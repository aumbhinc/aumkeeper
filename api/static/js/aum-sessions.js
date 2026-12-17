// Aum sessions page (#951). While the open session is still working, ask
// the server how it stands and reload the page when anything changed, so
// the page never shows more progress than the server has recorded. Checks
// start every 3 seconds, slow down to 30 seconds while nothing changes, and
// stop while the tab is hidden or once the session has finished.
(function () {
  "use strict";
  var box = document.querySelector("[data-session-live]");
  if (!box || !window.fetch) return;
  var id = box.getAttribute("data-id");
  var shown = box.getAttribute("data-signature");
  var status = box.querySelector(".ses-live");
  var delay = 3000, timer = null, stopped = false;

  // The same summary the server renders (handlers.SessionSignature): the
  // objective's status, then each step's ref=status, sorted.
  function signature(reply) {
    var parts = (reply.tasks || []).map(function (t) { return t.ref + "=" + t.status; });
    parts.sort();
    return reply.objective.status + ";" + parts.join(",");
  }

  function schedule() {
    if (stopped || document.hidden) return;
    timer = setTimeout(check, delay);
  }

  function check() {
    timer = null;
    fetch("/assistant/objectives/" + encodeURIComponent(id), {
      credentials: "same-origin", headers: { "Accept": "application/json" }
    }).then(function (res) {
      if (!res.ok) throw new Error(String(res.status));
      return res.json();
    }).then(function (reply) {
      if (signature(reply) !== shown) {
        stopped = true;
        location.reload();
        return;
      }
      delay = Math.min(delay * 2, 30000);
      schedule();
    }).catch(function () {
      // Keep the page as it is and try again later; say so once.
      if (status) status.textContent = "Couldn't check for updates. Trying again shortly.";
      delay = 30000;
      schedule();
    });
  }

  document.addEventListener("visibilitychange", function () {
    if (document.hidden) {
      if (timer) { clearTimeout(timer); timer = null; }
    } else if (!timer && !stopped) {
      delay = 3000;
      check();
    }
  });
  schedule();
})();
