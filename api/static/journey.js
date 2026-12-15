// Anonymous journey counts (#409). Sends an event name and the page key only:
// no cookie, no id, nothing typed into the demo or tools. Each event is sent
// once per browser tab (sessionStorage), and not at all when the browser asks
// not to be measured.
(() => {
  const script = document.currentScript;
  const path = script && script.dataset.page;
  if (!path || navigator.globalPrivacyControl || navigator.doNotTrack === "1") return;

  const once = event => {
    const key = "aum-journey-" + event;
    try {
      if (sessionStorage.getItem(key)) return;
      sessionStorage.setItem(key, "1");
    } catch (_) {
      return; // storage blocked: skip rather than count every page view
    }
    const body = new URLSearchParams({ event, path });
    fetch("/growth/event", {
      method: "POST",
      body,
      credentials: "omit",
      keepalive: true,
      referrerPolicy: "no-referrer",
    }).catch(() => {});
  };

  window.aumJourney = once;
  once("landing_entry");
  const done = document.querySelector("[data-journey-event]");
  if (done) once(done.dataset.journeyEvent);
})();
