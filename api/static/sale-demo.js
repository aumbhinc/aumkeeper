(() => {
  const form = document.getElementById("sample-sale-form");
  if (!form) return;

  const initialStock = Number(form.dataset.stock);
  const unitCents = Number(form.dataset.unitCents);
  const quantity = document.getElementById("sample-sale-quantity");
  const total = document.getElementById("sample-sale-total");
  const button = document.getElementById("sample-sale-submit");
  const stock = document.getElementById("sample-sale-stock");
  const receipt = document.getElementById("sample-sale-receipt");
  const status = document.getElementById("sample-sale-status");
  const dollars = new Intl.NumberFormat("en-US", {
    style: "currency",
    currency: "USD",
  });
  const saleTotal = count => dollars.format(count * unitCents / 100);

  quantity.addEventListener("change", () => {
    total.value = saleTotal(Number(quantity.value));
  });

  form.addEventListener("submit", event => {
    event.preventDefault();
    if (!receipt.hidden) return;

    const count = Number(quantity.value);
    const remaining = initialStock - count;
    const paid = saleTotal(count);
    stock.textContent = remaining;
    document.getElementById("sample-sale-items").textContent = `${count} × sparkling lemonade`;
    document.getElementById("sample-sale-paid").textContent = paid;
    quantity.disabled = true;
    button.hidden = true;
    receipt.hidden = false;
    if (window.aumJourney) window.aumJourney("demo_completed");
    status.textContent = `Sample sale recorded. ${remaining} bottles remain.`;
    document.getElementById("sample-sale-receipt-heading").focus();
  });

  form.addEventListener("reset", event => {
    event.preventDefault();
    const defaultOption = [...quantity.options].find(option => option.defaultSelected);
    quantity.value = defaultOption.value;
    quantity.disabled = false;
    total.value = saleTotal(Number(quantity.value));
    stock.textContent = initialStock;
    receipt.hidden = true;
    button.hidden = false;
    status.textContent = "Demo reset. Starting stock restored.";
    quantity.focus();
  });

  document.getElementById("sample-sale").hidden = false;
})();
