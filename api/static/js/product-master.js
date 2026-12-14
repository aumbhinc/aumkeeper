(() => {
  const presets = {
    Apparel: ['Size','Color','Material','Fit'],
    Grocery: ['Net weight','Flavor','Ingredients','Allergens','Storage'],
    Electronics: ['Model','Voltage','Power','Warranty'],
    Hardware: ['Dimensions','Material','Grade','Finish'],
    Automotive: ['OEM reference','Compatible models','Year range'],
    Cosmetics: ['Shade','Volume','Ingredients','Shelf life'],
    Pharmacy: ['Strength','Dosage form','Pack size','Storage'],
    Jewelry: ['Metal','Purity','Weight','Gemstone'],
    Restaurant: ['Portion','Ingredients','Allergens'],
    Manufacturing: ['Material','Dimensions','Tolerance','Standard']
  };
  const raw = document.getElementById('specifications');
  const rows = document.getElementById('spec-rows');
  const add = document.getElementById('spec-add');
  const select = document.getElementById('spec-set');
  const count = document.getElementById('spec-count');
  const limit = 40;
  const keys = () => Array.from(rows.children, row => row.querySelector('input').value.trim().toLowerCase());

  function sync() {
    const lines = [];
    for (const row of rows.children) {
      const [key,value] = Array.from(row.querySelectorAll('input'), el => el.value.trim());
      if (value || (key && row.dataset.suggested !== key)) lines.push(key + ': ' + value);
    }
    raw.value = lines.join('\n');
    select.disabled = add.disabled = rows.childElementCount >= limit;
    count.textContent = rows.childElementCount + ' of ' + limit + ' fields';
  }

  function append(key = '', value = '') {
    const row = document.createElement('div');
    row.className = 'spec-row';
    row.innerHTML = '<label class="f">Attribute<input class="in" maxlength="60" placeholder="Color"></label>' +
      '<label class="f">Value<input class="in" maxlength="250" placeholder="Enter value"></label>' +
      '<button type="button" class="btn plain" aria-label="Remove specification">×</button>';
    const [name,entry] = row.querySelectorAll('input');
    name.value = key;
    entry.value = value;
    row.querySelector('button').onclick = () => {
      const next = row.nextElementSibling?.querySelector('input');
      row.remove();
      sync();
      (next || add).focus();
    };
    rows.append(row);
    return name;
  }

  const lines = raw.value.split('\n').filter(line => line.trim());
  if (lines.length > limit || lines.some(line => !line.includes(':'))) return;
  for (const line of lines) {
    const i = line.indexOf(':');
    append(line.slice(0,i).trim(),line.slice(i+1).trim());
  }
  for (const industry of Object.keys(presets)) select.add(new Option(industry,industry));
  select.onchange = () => {
    for (const key of presets[select.value] || []) {
      if (rows.childElementCount < limit && !keys().includes(key.toLowerCase())) append(key).closest(".spec-row").dataset.suggested = key;
    }
    select.value = '';
    sync();
  };
  add.onclick = () => { append().focus(); sync(); };
  rows.addEventListener('input',sync);
  document.getElementById('spec-source').hidden = true;
  document.getElementById('spec-editor').hidden = false;
  sync();
})();
