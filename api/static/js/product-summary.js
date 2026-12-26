(() => {
  const form = document.getElementById('name').form;
  const value = id => document.getElementById(id).value.trim();
  const show = (id, text) => { document.getElementById('summary-' + id).textContent = text; };
  // money writes an amount in the business's currency, named on
  // <html data-currency…> (#1334). It returns null for US dollars, where the
  // page names none, so the code below keeps writing dollars as before.
  const money = (() => {
    const d = document.documentElement.dataset;
    if (!d.currency) return null;
    const sym = d.currencySymbol || d.currency + " ", lakh = "currencyLakh" in d;
    const places = d.currencyDecimals ? +d.currencyDecimals : 2;
    const group = i => lakh && i.length > 3 ? i.slice(0, -3).replace(/\B(?=(\d{2})+(?!\d))/g, ",") + "," + i.slice(-3) : i.replace(/\B(?=(\d{3})+(?!\d))/g, ",");
    return (v, most) => {
      let [i, f = ""] = Math.abs(v).toFixed(Math.max(places, most || 0)).split(".");
      while (f.length > places && f.endsWith("0")) f = f.slice(0, -1);
      return (v < 0 ? "-" : "") + sym + group(i) + (f ? "." + f : "");
    };
  })();
  const dollars = new Intl.NumberFormat('en-US', {style:'currency',currency:'USD'});
  const usd = money ? { format: v => money(v) } : dollars;
  const symbol = (document.documentElement.dataset.currencySymbol || '$').trim();
  function cents(id) {
    const raw = value(id).replace(/^\$/, '').split(symbol).join('').trim();
    return /^\d+(\.\d{1,2})?$/.test(raw) ? Math.round(Number(raw)*100) : NaN;
  }
  // What is left of a price once the tax inside it is taken off, by the same
  // rule as domain.SaleTax. No rate means the price is all yours.
  // A product's own tax (its category) replaces the business's rate.
  const own = document.getElementById('taxCategory');
  const kept = price => {
    const rate = own ? own.selectedOptions[0].dataset.rate : document.getElementById('summary-margin').dataset.taxRate;
    const milli = Math.round((Number(rate) || 0) * 1000);
    return milli ? price - Math.floor((price*milli*2 + 100000 + milli) / (2*(100000 + milli))) : price;
  };
  function refresh() {
    const price = cents('price'), cost = cents('cost');
    const stock = /^\d+$/.test(value('stockQuantity')) ? Number(value('stockQuantity')) : NaN;
    show('name', value('name') || 'Product summary');
    show('meta', ['brand','family','variant'].map(value).filter(Boolean).join(' · ') || 'Review before saving');
    show('price', Number.isFinite(price) ? usd.format(price/100) : '—');
    show('margin', price > 0 && Number.isFinite(cost) ? ((kept(price)-cost)*100/kept(price)).toFixed(1)+'%' : '—');
    show('stock', Number.isFinite(stock) ? stock.toLocaleString()+' '+value('unit') : '—');
    show('value', Number.isSafeInteger(cost*stock) ? usd.format(cost*stock/100) : '—');
  }
  form.addEventListener('input',refresh);
  window.addEventListener('pageshow',refresh);
  refresh();
})();
