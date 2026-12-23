// Menu photos (#1103) are made smaller before they are sent: the server takes
// up to 5 MB each, and a phone's camera can take larger ones. A PDF or
// spreadsheet is sent as it is.
(function () {
  var form = document.querySelector('[data-menu-form]');
  if (!form || !window.Promise || !window.DataTransfer) return;
  var input = form.querySelector('input[type=file]');
  var button = form.querySelector('button[type=submit]');
  var MAX_SIDE = 2400, SMALL = 2 * 1024 * 1024, WAIT_MS = 10000;

  function shrink(file) {
    return new Promise(function (resolve) {
      if (file.type.indexOf('image/') !== 0 || file.type === 'image/gif') return resolve(file);
      var url = URL.createObjectURL(file), img = new Image();
      var done = function (out) { URL.revokeObjectURL(url); resolve(out); };
      setTimeout(function () { resolve(file); }, WAIT_MS);
      img.onerror = function () { done(file); };
      img.onload = function () {
        try {
          var w = img.naturalWidth, h = img.naturalHeight, scale = Math.min(1, MAX_SIDE / Math.max(w, h));
          if (scale === 1 && file.size <= SMALL && /^image\/(jpeg|png|webp)$/.test(file.type)) return done(file);
          var c = document.createElement('canvas');
          c.width = Math.max(1, Math.round(w * scale));
          c.height = Math.max(1, Math.round(h * scale));
          var g = c.getContext('2d');
          g.fillStyle = '#fff';
          g.fillRect(0, 0, c.width, c.height);
          g.drawImage(img, 0, 0, c.width, c.height);
          c.toBlob(function (b) { done(b ? new File([b], 'menu.jpg', {type: 'image/jpeg'}) : file); }, 'image/jpeg', 0.85);
        } catch (e) { done(file); }
      };
      img.src = url;
    });
  }

  var sending = false;
  form.addEventListener('submit', function (e) {
    if (sending) { e.preventDefault(); return; }
    sending = true;
    button.disabled = true;
    button.textContent = 'Sending…';
    if (!input.files.length) return;
    e.preventDefault();
    Promise.all(Array.prototype.map.call(input.files, shrink)).then(function (files) {
      try {
        var all = new DataTransfer();
        files.forEach(function (f) { all.items.add(f); });
        input.files = all.files;
      } catch (err) { /* send the originals */ }
      form.submit();
    });
  });
  window.addEventListener('pageshow', function (e) {
    if (e.persisted) { sending = false; button.disabled = false; button.textContent = 'Read this menu'; }
  });
})();
