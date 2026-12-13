(() => {
  const form = document.getElementById('name').form;
  const value = id => document.getElementById(id).value.trim();
  const show = (id, text) => { document.getElementById('summary-' + id).textContent = text; };
  const usd = new Intl.NumberFormat('en-US', {style:'currency',currency:'USD'});
  function cents(id) {
    const raw = value(id).replace(/^\$/, '');
    return /^\d+(\.\d{1,2})?$/.test(raw) ? Math.round(Number(raw)*100) : NaN;
  }
  function refresh() {
    const price = cents('price'), cost = cents('cost');
    const stock = /^\d+$/.test(value('stockQuantity')) ? Number(value('stockQuantity')) : NaN;
    show('name', value('name') || 'Product summary');
    show('meta', ['brand','family','variant'].map(value).filter(Boolean).join(' · ') || 'Review before saving');
    show('price', Number.isFinite(price) ? usd.format(price/100) : '—');
    show('margin', price > 0 && Number.isFinite(cost) ? ((price-cost)*100/price).toFixed(1)+'%' : '—');
    show('stock', Number.isFinite(stock) ? stock.toLocaleString()+' '+value('unit') : '—');
    show('value', Number.isSafeInteger(cost*stock) ? usd.format(cost*stock/100) : '—');
  }
  form.addEventListener('input',refresh);
  window.addEventListener('pageshow',refresh);
  refresh();
})();
