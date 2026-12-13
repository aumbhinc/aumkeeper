(() => {
  const form = document.getElementById('transfer-form');
  const {from, to, units, newLocation} = form.elements;
  const preview = document.getElementById('transfer-preview');
  function update() {
    for (const opt of to.options) opt.disabled = opt.value === from.value;
    if (from.value === to.value) to.value = '';
    const creating = to.value === '-1';
    document.getElementById('new-location-row').hidden = !creating;
    newLocation.required = creating;
    const source = from.selectedOptions[0];
    units.max = source.dataset.available;
    const dest = creating ? newLocation.value.trim() : to.selectedOptions[0]?.textContent;
    const target = Number(to.selectedOptions[0]?.dataset.balance || 0);
    const origin = source.textContent.split(' · ')[0];
    preview.textContent = '';
    if (units.validity.rangeOverflow) {
      preview.textContent = 'Only ' + units.max + ' available at ' + origin + '.';
    } else if (to.value && dest && units.validity.valid) {
      preview.textContent = 'After transfer · ' + origin + ' ' + (Number(units.max) - units.valueAsNumber) +
        ' · ' + dest + ' ' + (target + units.valueAsNumber);
    }
  }
  form.addEventListener('input', update);
  form.addEventListener('change', update);
  update();
})();
