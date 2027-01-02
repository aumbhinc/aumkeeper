// Count stock with a barcode scanner or the phone camera (#1651).
// Typed numbers are kept on this device only, until the count is posted or
// discarded; nothing is sent before the owner presses Review count.
(() => {
  const byId = id => document.getElementById(id);
  const main = byId('stock-count');
  if (!main) return;
  const KEY = 'aumkeeper.count.' + main.dataset.business;
  const MODE_KEY = 'aumkeeper.count.scan-adds';
  const storage = {
    get(k) { try { return localStorage.getItem(k); } catch { return null; } },
    set(k, v) { try { localStorage.setItem(k, v); } catch { /* this page only */ } },
    remove(k) { try { localStorage.removeItem(k); } catch { /* nothing kept */ } },
  };

  // draft.n: product ID -> {v: typed number, s: the page's newest stock
  // movement when typed, m: the newest one of this product}.
  // draft.sent: form token -> the numbers submitted with it.
  let draft = { n: {}, sent: {} };
  try {
    const d = JSON.parse(storage.get(KEY));
    if (d && d.n && d.sent) draft = d;
  } catch { /* unreadable: start again */ }
  const save = () => {
    if (Object.keys(draft.n).length || Object.keys(draft.sent).length) storage.set(KEY, JSON.stringify(draft));
    else storage.remove(KEY);
  };

  // Drop the numbers whose count has since been posted or discarded. A
  // number changed after it was submitted stays, as newly typed.
  for (const token of (main.dataset.closed || '').split(' ')) {
    const sent = token && Object.hasOwn(draft.sent, token) && draft.sent[token];
    if (!sent) continue;
    for (const [id, v] of Object.entries(sent)) {
      if (draft.n[id]?.v === v) delete draft.n[id];
      else if (draft.n[id]) { delete draft.n[id].s; delete draft.n[id].m; }
    }
    delete draft.sent[token];
  }
  save();

  const list = byId('count-list');
  if (!list) return; // the review page
  const form = list.closest('form');
  const since = form.elements.since;
  const pageSince = since.value;
  const box = byId('scan-box');
  const adds = byId('scan-adds');
  const status = byId('scan-status');
  const restored = byId('scan-restored');
  const clear = byId('scan-clear');
  const countInput = el => el?.matches?.('input[name^="count-"]') ? el : null;

  // Packs: a product's pack boxes and its single units always add up to its
  // count box, which is what is kept and sent. They have no name, so they
  // are never sent themselves.
  const packInput = el => el?.matches?.('.sc-packs input') ? el : null;
  const packsOf = input => [...input.closest('li').querySelectorAll('.sc-packs input')];
  // A number typed or scanned into the count box is all single units.
  function syncPacks(input) {
    for (const f of packsOf(input)) f.value = f.dataset.units === '1' ? input.value : '';
  }
  function countPacks(field) {
    const input = field.closest('li').querySelector('input[name^="count-"]');
    const fields = packsOf(input);
    input.value = fields.every(f => f.value === '') ? ''
      : String(fields.reduce((n, f) => n + (parseInt(f.value, 10) || 0) * Number(f.dataset.units), 0));
    keep(input);
  }
  // "Not sure" is offered once there is a number, and is kept with it.
  const unsureOf = input => input.closest('li').querySelector('.sc-unsure input');
  function showUnsure(input) {
    const box = unsureOf(input);
    if (!box) return;
    if (input.value === '') box.checked = false;
    box.closest('label').hidden = input.value === '';
  }
  function showPacks(li) {
    showUnsure(li.querySelector('input[name^="count-"]'));
    const packs = li.querySelector('.sc-packs');
    if (!packs) return;
    packs.hidden = false;
    syncPacks(li.querySelector('input[name^="count-"]'));
    // A wrong number in a closed box would stop the form without a word.
    packs.addEventListener('invalid', () => { packs.open = true; }, true);
  }
  // A large catalog's page has some of its products; the server sends the
  // others as they are searched for, scanned or typed earlier (#1395).
  const paged = list.dataset.found !== undefined;

  async function fetchRows(params, signal) {
    const res = await fetch('/products/counts/rows?' + new URLSearchParams(params),
      { credentials: 'same-origin', signal: signal || AbortSignal.timeout?.(15000) });
    if (!res.ok) throw new Error();
    const t = document.createElement('template');
    t.innerHTML = await res.text();
    const ul = t.content.querySelector('[data-rows]');
    if (!ul) throw new Error();
    return { rows: [...ul.children], found: ul.dataset.found, next: Number(ul.dataset.next) || 0 };
  }

  // seen sends what the product's stock was when its number was typed: from
  // the kept number, or else as this page shows it. A number kept before
  // products had this goes by the form's "since".
  function seen(input) {
    const e = draft.n[input.name.slice('count-'.length)];
    const field = input.parentElement.querySelector('input[name^="seen-"]');
    if (!field) return;
    field.disabled = false;
    field.value = e ? e.m ?? '' : input.dataset.seen;
  }

  // fill puts the number kept on this device for a box into it. The device
  // copy is what was last typed, so it wins over a blank or a value the
  // server sent; a box with no kept number is left as it is.
  function fill(input) {
    const e = input && draft.n[input.name.slice('count-'.length)];
    if (!e) return false;
    if (e.s === undefined) Object.assign(e, { s: pageSince, m: input.dataset.seen });
    input.value = e.v;
    if (unsureOf(input)) unsureOf(input).checked = !!e.u;
    showUnsure(input);
    seen(input);
    syncPacks(input);
    return true;
  }

  // adopt puts a fetched row on the list, filled from the device, or gives
  // the one already there, which keeps what was typed in it. A row comes
  // blank from the server, so without this a scan in "scan adds" mode
  // would count 1 over a kept 8 (#1395).
  function adopt(li) {
    const have = byId(li.querySelector('input')?.id);
    if (have) return have.closest('li');
    showPacks(li);
    fill(countInput(li.querySelector('input')));
    list.append(li);
    return li;
  }

  // A count keeps the oldest "since" of its numbers, so a sale made between
  // counting and a reload is still asked about at review.
  function useSince() {
    let oldest = pageSince;
    for (const e of Object.values(draft.n)) {
      if (e.s !== undefined && Number(e.s) < Number(oldest)) oldest = e.s;
    }
    since.value = oldest;
  }

  function showClear() {
    byId('scan-draft').hidden = Object.keys(draft.n).length === 0;
  }

  function remember(input) {
    syncPacks(input);
    keep(input);
  }

  function keep(input) {
    const id = input.name.slice('count-'.length);
    if (input.value === '') delete draft.n[id];
    else if (draft.n[id]?.s !== undefined) draft.n[id].v = input.value;
    else draft.n[id] = { v: input.value, s: pageSince, m: input.dataset.seen };
    showUnsure(input);
    if (draft.n[id]) draft.n[id].u = unsureOf(input)?.checked || undefined;
    seen(input);
    useSince();
    save();
    showClear();
  }

  // maxCountIDs in api/handlers/stock_count_page.go: how many products one
  // request for rows may name.
  const MAX_IDS = 500;
  const review = form.querySelector('button[type=submit]');

  async function restore() {
    // The boxes already on the page are filled at once, before anything is
    // fetched: scanning works while the other rows load, and a scan adds to
    // what is in the box. A number typed before this script ran is newer
    // than the device copy, so it is kept instead.
    const typed = [];
    for (const input of list.querySelectorAll('input[name^="count-"]')) {
      if (input.value !== input.defaultValue) typed.push(input);
      else fill(input);
    }
    const earlier = Object.keys(draft.n).filter(id => !typed.some(i => i.id === 'count-' + id));
    // Numbers the server sent back after an error are part of the draft too.
    for (const input of list.querySelectorAll('input[name^="count-"][value]:not([value=""])')) {
      if (!draft.n[input.name.slice('count-'.length)]) remember(input);
    }
    for (const input of typed) remember(input);
    const missing = Object.keys(draft.n).filter(id => !byId('count-' + id));
    let failed = false;
    if (paged && missing.length) {
      // Every kept number is asked for, a batch at a time; only once every
      // batch has answered is a product the server left out known to be gone.
      // adopt fills each row as it comes, as it does for a scan or a search.
      review.disabled = true;
      try {
        for (let i = 0; i < missing.length; i += MAX_IDS) {
          for (const li of (await fetchRows({ ids: missing.slice(i, i + MAX_IDS).join(',') })).rows) adopt(li);
        }
      } catch { // keep them for the next visit: nothing typed is dropped
        failed = true;
      } finally {
        review.disabled = false;
      }
    }
    // Every box was filled as it came onto the page, and has been kept up
    // to date since, so here the numbers are only counted.
    let kept = 0;
    for (const id of earlier) {
      if (!draft.n[id]) continue; // cleared while the rows loaded
      if (byId('count-' + id)) kept++;
      // No longer an active product: it can't be submitted. After a failed
      // load that isn't known, so the number stays for the next visit.
      else if (!failed) delete draft.n[id];
    }
    const filled = kept === 1 ? '1 number typed earlier on this device is filled in.' : kept + ' numbers typed earlier on this device are filled in.';
    if (failed) restored.textContent = (kept ? filled + ' Others' : 'Numbers typed earlier on this device') + ' could not be loaded. Check the connection and reload the page.';
    else if (kept) restored.textContent = filled;
    useSince();
    save();
    showClear();
  }
  for (const li of list.children) showPacks(li);
  restore();

  form.addEventListener('input', e => {
    if (countInput(e.target)) remember(e.target);
    else if (packInput(e.target)) countPacks(e.target);
    else if (e.target.matches('.sc-unsure input')) keep(e.target.closest('li').querySelector('input[name^="count-"]'));
  });
  form.addEventListener('submit', () => {
    useSince();
    // Only what the form carries is sent. A kept number whose row could not
    // be loaded, or whose box doesn't hold it, stays on this device when this
    // count is posted or discarded.
    const sent = {};
    for (const [id, e] of Object.entries(draft.n)) {
      const input = byId('count-' + id);
      if (input && input.value === e.v) sent[id] = e.v;
    }
    // A product without a number needs nothing sent about it.
    for (const field of list.querySelectorAll('input[name^="seen-"]')) {
      field.disabled = field.parentElement.querySelector('input[name^="count-"]').value === '';
    }
    draft.sent[form.elements.token.value] = sent;
    save();
  });
  clear.onclick = () => {
    if (!confirm('Clear all the numbers typed for this count?')) return;
    draft = { n: {}, sent: {} };
    save();
    for (const input of list.querySelectorAll('input[name^="count-"]')) { input.value = ''; seen(input); syncPacks(input); showUnsure(input); }
    since.value = pageSince;
    restored.textContent = '';
    status.textContent = '';
    showClear();
    box.focus();
  };

  function show(input) {
    const row = input.closest('li');
    if (row.hidden) {
      const filter = byId('count-filter');
      if (filter) {
        filter.value = '';
        filter.dispatchEvent(new Event('input'));
      }
      row.hidden = false;
    }
    row.scrollIntoView({ block: 'center' });
  }

  let waiting = 0;
  async function handle(code) {
    let found;
    try {
      const res = await fetch('/products/lookup?scan=1&code=' + encodeURIComponent(code),
        { headers: { Accept: 'application/json' }, signal: AbortSignal.timeout?.(10000) });
      if (!res.ok) throw new Error();
      found = await res.json();
    } catch {
      status.textContent = 'Could not look up ' + code + '. Check the connection and scan it again.';
      return;
    }
    if (!found.found) {
      status.textContent = 'No product has the code ' + code + '. Nothing was counted.';
      ask(code);
      return;
    }
    await count(found, code, false);
  }

  // count puts a scanned product's number in. fresh says the product or its
  // pack was saved just now, so its row on the page is missing or old.
  async function count(found, code, fresh) {
    let input = byId('count-' + found.id);
    if (!input || fresh) {
      try {
        const row = (await fetchRows({ ids: String(found.id) })).rows[0];
        if (row && input) renewPacks(input.closest('li'), row);
        else if (row) input = adopt(row).querySelector('input');
      } catch {
        status.textContent = 'Could not look up ' + code + '. Check the connection and scan it again.';
        return;
      }
    }
    if (!input) {
      status.textContent = found.name + ' (code ' + code + ') is not on this list. Only products that are active or a draft, and keep stock, are counted.';
      return;
    }
    const pack = found.pack && found.units ? '. ' + found.pack + ': ' + found.units + ' units' : '';
    show(input);
    if (adds.checked) {
      input.value = String((parseInt(input.value, 10) || 0) + (pack ? found.units : 1));
      remember(input);
      status.textContent = found.name + pack + '. Counted so far: ' + input.value;
      return;
    }
    const field = pack && packsOf(input).find(f => Number(f.dataset.units) === found.units);
    if (field) field.closest('details').open = true;
    status.textContent = found.name + pack + (field ? '. Type how many of these packs.' : pack ? '. Type the number of single units.' : '. Type the number on the shelf.');
    // Don't move the cursor while the next code is arriving.
    if (waiting <= 1 && box.value === '') {
      const to = field || input;
      to.focus({ preventScroll: true });
      to.select();
    }
  }

  function renewPacks(have, row) {
    const packs = row.querySelector('.sc-packs');
    if (!packs) return;
    have.querySelector('.sc-packs')?.remove();
    have.append(packs);
    showPacks(have);
  }

  // A barcode that no product has: the person holding it says what it is,
  // it is saved, and the count goes on (#458). Nothing is guessed.
  const learn = byId('learn');
  const say = learn.elements;
  let asked = '', product = 0, saving = false, matching = 0, matches = null;

  // whole says whether a code has the check digit of a UPC or EAN.
  function whole(code) {
    if (!/^(\d{8}|\d{12,14})$/.test(code)) return false;
    const sum = [...code].reverse().reduce((n, d, i) => n + Number(d) * (i % 2 ? 3 : 1), 0);
    return sum % 10 === 0;
  }
  function fail(text) {
    byId('learn-error').textContent = text;
    byId('learn-error').hidden = !text;
  }
  function layout() {
    byId('learn-new').hidden = byId('learn-more').hidden = product !== 0;
    byId('learn-chosen').hidden = product === 0;
    byId('learn-pack').hidden = say.units.disabled = say.packName.disabled = say.kind.value !== 'pack';
    say.units.required = say.kind.value === 'pack';
    say.name.required = product === 0;
  }
  function ask(code) {
    if (!learn.hidden) {
      if (code !== asked) status.textContent = 'Save or skip the new barcode first, then scan ' + code + ' again.';
      return;
    }
    learn.reset();
    asked = code;
    product = 0;
    byId('learn-code').textContent = code;
    byId('learn-odd').hidden = whole(code);
    byId('learn-have').hidden = true;
    fail('');
    layout();
    learn.hidden = false;
    learn.scrollIntoView({ block: 'center' });
    if (waiting <= 1 && box.value === '') say.name.focus({ preventScroll: true });
  }
  function close() {
    learn.hidden = true;
    asked = '';
    clearTimeout(matching);
    matches?.abort();
    box.focus();
  }
  byId('learn-skip').onclick = () => {
    status.textContent = asked + ' was skipped. Nothing was counted.';
    close();
  };
  byId('learn-other').onclick = () => { product = 0; layout(); say.name.focus(); };
  learn.addEventListener('change', e => { if (e.target.name === 'kind') { layout(); if (!byId('learn-pack').hidden) say.units.focus(); } });

  // While a name is typed, the products that have it are offered, so one
  // that is already there gets the barcode and is not added twice.
  say.name.addEventListener('input', () => {
    clearTimeout(matching);
    matching = setTimeout(async () => {
      matches?.abort();
      const text = say.name.value.trim(), ctl = matches = new AbortController();
      const have = byId('learn-have'), to = byId('learn-matches');
      if (text.length < 2) { have.hidden = true; return; }
      let rows;
      try {
        rows = (await fetchRows({ q: text }, ctl.signal)).rows.slice(0, 5);
      } catch { return; } // it can still be added by name
      if (ctl !== matches || learn.hidden) return;
      to.replaceChildren(...rows.map(li => {
        const b = document.createElement('button');
        b.type = 'button';
        b.className = 'sc-btn';
        b.textContent = li.querySelector('.sc-name').firstChild.textContent.trim();
        b.onclick = () => {
          product = Number(li.querySelector('input').name.slice('count-'.length));
          byId('learn-chosen-name').textContent = b.textContent;
          fail('');
          layout();
        };
        return b;
      }));
      have.hidden = rows.length === 0;
    }, 300);
  });

  // A scanner fired into one of these boxes must not become a name or a
  // number, and Enter doesn't save half an answer.
  let typed = [];
  learn.addEventListener('focusin', () => { typed = []; });
  learn.addEventListener('keydown', e => {
    if (!e.target.matches('input:not([type="radio"])')) return;
    if (e.key.length === 1) { typed.push({ key: e.key, at: e.timeStamp, before: e.target.value }); return; }
    if (e.key !== 'Enter') { if (e.key !== 'Shift') typed = []; return; }
    e.preventDefault();
    let start = typed.length, next = e.timeStamp;
    while (start > 0 && next - typed[start - 1].at < 50) next = typed[--start].at;
    const burst = typed.slice(start);
    typed = [];
    if (burst.length < 4) return;
    e.target.value = burst[0].before;
    scan(burst.map(k => k.key).join(''));
  });

  learn.addEventListener('submit', async e => {
    e.preventDefault();
    if (saving) return;
    saving = true;
    fail('');
    const code = asked, body = new URLSearchParams({ code, kind: say.kind.value });
    if (product) body.set('product', product);
    else for (const f of ['name', 'category', 'price']) body.set(f, say[f].value);
    if (say.kind.value === 'pack') { body.set('units', say.units.value); body.set('packName', say.packName.value); }
    let found;
    try {
      const res = await fetch('/products/counts/learn', { method: 'POST', body, credentials: 'same-origin', signal: AbortSignal.timeout?.(15000) });
      found = await res.json();
    } catch {
      found = { error: 'That could not be saved. Check the connection and try again.' };
    }
    saving = false;
    if (!found.found) { fail(found.error || 'That could not be saved. Please try again.'); return; }
    close();
    await count(found, code, true);
  });

  let queue = Promise.resolve();
  function scan(code) {
    code = code.trim();
    if (!code) return;
    waiting++;
    status.textContent = 'Looking up ' + code + '…';
    queue = queue.then(() => handle(code)).finally(() => waiting--);
  }

  box.addEventListener('keydown', e => {
    if (e.key !== 'Enter') return;
    e.preventDefault();
    const code = box.value;
    box.value = '';
    scan(code);
  });

  // A handheld scanner types far faster than a person, and a barcode is
  // longer than any real count. If one fires while the cursor is in a count
  // box, that code is looked up, not counted.
  let keys = [];
  list.addEventListener('focusin', e => {
    keys = [];
    if (countInput(e.target) || packInput(e.target)) e.target.enterKeyHint = 'done';
  });
  list.addEventListener('keydown', e => {
    const input = countInput(e.target) || packInput(e.target);
    if (!input) return;
    if (e.key.length === 1) {
      keys.push({ key: e.key, at: e.timeStamp, before: input.value });
      return;
    }
    if (e.key !== 'Enter') {
      if (e.key !== 'Shift') keys = [];
      return;
    }
    e.preventDefault(); // Enter goes back to the scan box; it never submits
    let start = keys.length, next = e.timeStamp;
    while (start > 0 && next - keys[start - 1].at < 50) next = keys[--start].at;
    let burst = keys.slice(start);
    // Eight or more keys is never a count, even from a slow scanner: keep a
    // fast tail only when it is itself a whole barcode.
    if (keys.length >= 8) burst = burst.length >= 8 ? burst : keys;
    else if (burst.length < 4) burst = [];
    keys = [];
    box.focus();
    if (burst.length) {
      input.value = burst[0].before;
      if (packInput(input)) countPacks(input);
      else remember(input);
      scan(burst.map(k => k.key).join(''));
    }
  });

  // Enter in a count box never sends the form, even when the cursor moved
  // into the box between the key going down and its character arriving.
  list.addEventListener('keypress', e => {
    if (e.key === 'Enter' && e.target.matches('input')) e.preventDefault();
  });

  // Finding a product in a large catalog asks the server. Rows already on
  // the list stay, hidden or not, so what was typed in them is sent.
  const find = byId('count-find');
  if (paged && find) {
    const q = byId('count-q'), shown = byId('count-shown'), more = byId('count-more');
    const first = shown.textContent;
    let next = Number(list.dataset.next) || 0, call = null, timer = 0;
    const search = async append => {
      clearTimeout(timer);
      call?.abort();
      const ctl = call = new AbortController();
      const text = q.value.trim();
      setTimeout(() => ctl.abort(), 15000);
      try {
        const r = await fetchRows({ q: text, offset: append ? next : 0 }, ctl.signal);
        if (ctl !== call) return;
        if (!append) for (const li of list.children) li.hidden = true;
        for (const li of r.rows) {
          const row = adopt(li);
          list.append(row);
          row.hidden = false;
        }
        next = r.next;
        shown.textContent = !text ? first : r.found === '1' ? '1 product matches.' : (r.found || '0') + ' products match.';
      } catch {
        if (ctl === call) shown.textContent = 'Could not search. Check the connection and try again.';
      }
      if (ctl === call) more.hidden = !next;
    };
    find.addEventListener('submit', e => { e.preventDefault(); search(false); });
    q.addEventListener('input', () => { clearTimeout(timer); timer = setTimeout(() => search(false), 300); });
    more.addEventListener('click', e => { e.preventDefault(); search(true); });
  }

  adds.checked = storage.get(MODE_KEY) === '1';
  adds.onchange = () => {
    storage.set(MODE_KEY, adds.checked ? '1' : '0');
    box.focus();
  };

  // Camera: the same vendored reader Add product uses (product-labels.js).
  const scanner = byId('scanner');
  const video = byId('camera-feed');
  const camera = byId('scan-camera');
  camera.hidden = !navigator.mediaDevices?.getUserMedia;
  let session = 0;
  let controls;
  function stop() {
    session++;
    controls?.stop();
    controls = null;
    video.srcObject?.getTracks().forEach(track => track.stop());
    video.srcObject = null;
    scanner.close();
  }
  scanner.oncancel = stop;
  byId('stop-scan').onclick = stop;
  window.addEventListener('pagehide', stop);
  camera.onclick = async () => {
    const current = ++session;
    scanner.showModal();
    try {
      if (!window.ZXingBrowser) {
        await new Promise((resolve, reject) => {
          const script = document.createElement('script');
          script.src = '/static/js/vendor/zxing.js';
          script.onload = resolve;
          script.onerror = reject;
          document.head.append(script);
        });
      }
      if (current !== session) return;
      const reader = new ZXingBrowser.BrowserMultiFormatOneDReader();
      const stream = await navigator.mediaDevices.getUserMedia({video: {facingMode: {ideal: 'environment'}}});
      if (current !== session) {
        stream.getTracks().forEach(track => track.stop());
        return;
      }
      video.srcObject = stream;
      await video.play();
      if (current !== session) return;
      const active = reader.scan(video, result => {
        if (result && current === session) {
          stop();
          scan(result.getText());
        }
      });
      if (current === session) controls = active;
      else active.stop();
    } catch {
      if (current !== session) return;
      stop();
      status.textContent = 'Camera unavailable. Allow camera access, use a handheld scanner or type the code.';
      box.focus();
    }
  };

  byId('scan-card').hidden = false;
  box.focus();
})();
