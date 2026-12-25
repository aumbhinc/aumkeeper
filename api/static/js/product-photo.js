(() => {
  const photo = document.getElementById('image');
  const button = document.getElementById('photo-fill');
  const status = document.getElementById('photo-status');
  const unit = document.getElementById('unit');
  let defaultUnit = unit.value === 'each' && !photo.form.querySelector('[aria-invalid=true]');
  unit.addEventListener('input', () => { defaultUnit = false; });
  let request;
  photo.addEventListener('image:ready', () => {
    request?.abort();
    button.disabled = false;
    status.textContent = '';
  });

  button.onclick = async () => {
    const file = photo.files[0];
    if (!file) return;
    const controller = new AbortController();
    request = controller;
    button.disabled = true;
    status.textContent = 'Reading product details…';
    const body = new FormData();
    body.append('image', file);
    try {
      const response = await fetch('/assistant/product-photo', {method:'POST', body, signal:controller.signal});
      if (!response.ok) throw new Error();
      const draft = await response.json();
      if (controller.signal.aborted || file !== photo.files[0]) return;
      const filled = [];
      // A price tag in another currency comes back as a question (#1342).
      const ask = draft.question ? ' ' + draft.question : '';
      for (const id of ['name','brand','category','description','unit','barcode','sku','price']) {
        const field = document.getElementById(id);
        if (!draft[id] || (field.value.trim() && !(field === unit && defaultUnit))) continue;
        field.value = draft[id];
        field.dispatchEvent(new Event('input', {bubbles:true}));
        field.dispatchEvent(new Event('change', {bubbles:true}));
        filled.push(id === 'sku' ? 'SKU' : id);
      }
      status.textContent = (filled.length
        ? 'Review before saving: ' + filled.join(', ') + '. Existing entries were kept.'
        : 'No new details found. Try a clearer photo or fill in the fields manually.') + ask;
    } catch {
      if (!controller.signal.aborted) status.textContent = 'Could not read this photo. Try again or enter details manually.';
    } finally {
      if (request === controller) button.disabled = false;
    }
  };
})();
