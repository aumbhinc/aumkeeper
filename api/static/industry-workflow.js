for (const link of document.querySelectorAll("[data-industry-click]")) {
  const count = () => {
    fetch(link.dataset.industryClick, {
      method: "POST",
      credentials: "omit",
      keepalive: true,
      referrerPolicy: "no-referrer",
    }).catch(() => {});
  };
  link.addEventListener("click", count);
  link.addEventListener("auxclick", event => {
    if (event.button === 1) count();
  });
}
