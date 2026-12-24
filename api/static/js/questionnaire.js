// The owner questionnaire (#1569) works without this script. With it, answers
// save while they are typed, and photos are made smaller before they are sent,
// which also leaves out where they were taken.
(function () {
  'use strict';
  var form = document.getElementById('questions'), state = document.getElementById('state');
  if (!form || !state || !window.fetch || !window.FormData) return;
  var MAX_SIDE = 2400, waiting = {}, timer = 0, sending = false, uploads = 0;

  function say(text) { state.textContent = text; state.hidden = !text; }

  function save() {
    clearTimeout(timer); timer = 0;
    var names = Object.keys(waiting);
    if (sending || !names.length) return;
    var body = new URLSearchParams(), sent = waiting;
    names.forEach(function (n) { body.set(n, sent[n]); });
    waiting = {}; sending = true; say('Saving…');
    fetch(form.dataset.save, { method: 'POST', body: body, headers: { 'X-Requested-With': 'fetch' }, credentials: 'same-origin', keepalive: true }).then(function (r) {
      if (r.ok) { say('Saved'); return; }
      return r.text().then(function (t) {
        say(r.status === 422 || r.status === 429 ? t : 'This link no longer works. Ask AumKeeper for a new one.');
        if (r.status === 429) throw new Error('later');
      });
    }).catch(function (e) {
      // Keep them, and try again when the connection may be back.
      names.forEach(function (n) { if (!(n in waiting)) waiting[n] = sent[n]; });
      if (e.message !== 'later') say('Not saved yet. Check your connection: we keep trying.');
      timer = setTimeout(save, 8000);
    }).then(function () {
      sending = false;
      if (Object.keys(waiting).length && !timer) timer = setTimeout(save, 600);
    });
  }

  function changed(e) {
    var el = e.target;
    if (el.form !== form || !el.name) return;
    waiting[el.name] = el.type === 'checkbox' ? (el.checked ? '1' : '') : el.value;
    clearTimeout(timer);
    timer = setTimeout(save, e.type === 'change' ? 50 : 900);
  }
  document.addEventListener('input', changed);
  document.addEventListener('change', changed);
  window.addEventListener('online', save);
  document.addEventListener('visibilitychange', function () { if (document.hidden) save(); });

  function smaller(file) {
    if (!/^image\//.test(file.type)) return Promise.resolve(file);
    return new Promise(function (done) {
      var url = URL.createObjectURL(file), img = new Image();
      img.onerror = function () { URL.revokeObjectURL(url); done(file); };
      img.onload = function () {
        try {
          var scale = Math.min(1, MAX_SIDE / Math.max(img.naturalWidth, img.naturalHeight));
          var c = document.createElement('canvas');
          c.width = Math.round(img.naturalWidth * scale); c.height = Math.round(img.naturalHeight * scale);
          c.getContext('2d').drawImage(img, 0, 0, c.width, c.height);
          c.toBlob(function (b) { URL.revokeObjectURL(url); done(b || file); }, 'image/jpeg', 0.85);
        } catch (err) { URL.revokeObjectURL(url); done(file); }
      };
      img.src = url;
    });
  }

  Array.prototype.forEach.call(document.querySelectorAll('form.upload'), function (up) {
    var input = up.querySelector('input[type=file]'), button = up.querySelector('button');
    button.hidden = true; // choosing is enough
    input.addEventListener('change', function () {
      var files = Array.prototype.slice.call(input.files), n = 0;
      if (!files.length) return;
      uploads++; input.disabled = true; save();
      (function next() {
        if (n === files.length && (sending || Object.keys(waiting).length)) { setTimeout(next, 300); return; }
        if (n === files.length) { location.hash = up.closest('section').id; location.reload(); return; }
        say('Adding ' + (n + 1) + ' of ' + files.length + '…');
        smaller(files[n]).then(function (blob) {
          var body = new FormData();
          body.append('question', up.elements.question.value);
          body.append('file', blob, blob.type === 'application/pdf' ? 'menu.pdf' : 'photo.jpg');
          return fetch(up.action, { method: 'POST', body: body, headers: { 'X-Requested-With': 'fetch' }, credentials: 'same-origin' });
        }).then(function (r) {
          if (r.ok) { n++; next(); return; }
          return r.text().then(function (t) { throw new Error(r.status === 404 ? 'This link no longer works. Ask AumKeeper for a new one.' : t); });
        }).catch(function (e) {
          uploads--; input.disabled = false; input.value = '';
          say((n ? n + ' added. ' : '') + (e instanceof TypeError ? 'The photo was not sent. Check your connection and choose it again.' : e.message));
        });
      })();
    });
  });

  form.addEventListener('submit', function (e) {
    if (uploads) { e.preventDefault(); say('Wait until your photos are added.'); return; }
    clearTimeout(timer); waiting = {}; // the form carries every answer
  });
})();
