const embeddedShop = location.pathname === "/assistant/practice/";
$("back").hidden = !embeddedShop;
const examples = new Map();
const items = new Map([
  ["Green tea", [8, 350, 600]],
  ["Honey", [4, 525, 900]],
  ["Oat milk", [8, 200, 450]],
]);
const usd = (c) => "$" + (c / 100).toFixed(2);
let revenue = 0,
  profit = 0,
  revision = 0,
  mode;
function display() {
  $("sales").textContent = usd(revenue);
  $("gross").textContent = usd(profit);
  $("units").textContent = [...items.values()].reduce((t, i) => t + i[0], 0);
  $("stock").replaceChildren();
  for (const [name, [units, cost, price]] of items) {
    const row = document.createElement("div");
    row.className = "row";
    row.textContent = name + " · " + units + " units";
    const b = document.createElement("button");
    b.textContent = "Ask about " + name;
    const query = "How many " + name + " are left?";
    examples.set(query.toLowerCase(), {
      action: "stock",
      product: name,
      units: 0,
    });
    b.onclick = () => {
      $("q").value = query;
      $("ask").requestSubmit();
      $("response").scrollIntoView({ block: "nearest" });
    };
    row.append(b);
    $("stock").append(row);
  }
}
function record(text) {
  if (!$("log").children.length) $("log").replaceChildren();
  const p = document.createElement("p");
  p.textContent = text;
  $("log").prepend(p);
  revision++;
  $("response").hidden = true;
  $("edit").hidden = true;
  display();
}
function receive(name, n, c) {
  const i = items.get(name) || [0, 0, 0];
  i[1] = Math.round((i[0] * i[1] + n * c) / (i[0] + n));
  i[0] += n;
  items.set(name, i);
}
on("save", () => {
  if (!calc()) return;
  for (const a of $("lines").children) {
    const [name, n, c] = a.children;
    receive(name.value.trim(), Number(n.value), Math.round(c.value * 100));
  }
  record("Invoice restock · " + $("total").textContent);
  closeDraft();
  $("raw").value = "";
  notice("Inventory updated.");
});
function answer(text) {
  $("response").hidden = false;
  $("answer").textContent = text;
  $("edit").hidden = true;
}
function preview() {
  const [stock] = items.get($("product").value),
    n = Number($("qty").value);
  const sale = mode === "sale";
  $("sum").textContent =
    usd(n * Math.round($("rate").value * 100)) +
    " · " +
    stock +
    " → " +
    (sale ? stock - n : stock + n) +
    " units";
  $("approve").disabled = (sale && stock < n) || !$("edit").checkValidity();
  if (sale && stock < n) $("sum").textContent = "Only " + stock + " available";
}
function price() {
  $("rate").value = (
    items.get($("product").value)[mode === "sale" ? 2 : 1] / 100
  ).toFixed(2);
  preview();
}
$("product").onchange = price;
$("qty").oninput = $("rate").oninput = preview;
$("edit").onsubmit = (e) => {
  e.preventDefault();
  if ($("edit").hidden) return;
  preview();
  if ($("approve").disabled) return;
  const name = $("product").value,
    n = Number($("qty").value),
    c = Math.round($("rate").value * 100),
    i = items.get(name);
  if (mode === "sale") {
    i[0] -= n;
    revenue += n * c;
    profit += (c - i[1]) * n;
  } else receive(name, n, c);
  const text = mode + " · " + n + " × " + name + " · " + usd(n * c);
  record(text);
  answer("Recorded demo " + text);
};
on("cancelEdit", () => answer("Draft cancelled."));
$("ask").onsubmit = async (e) => {
  e.preventDefault();
  const id = ++revision;
  answer("Asking Claude…");
  try {
    const demo = examples.get($("q").value.trim().toLowerCase());
    let data = demo;
    if (!demo) {
      if (embeddedShop) return answer("Choose a sample command below. Claude is off in the practice shop.");
      const r = await fetch("/ask", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          request: $("q").value,
          products: [...items.keys()],
        }),
      });
      data = await r.json();
      if (id !== revision) return;
      if (!r.ok) return answer(data.error);
    }
    const { action, product, units } = data;
    if (action === "clarify")
      return answer(
        "Try one product and a quantity, or ask for session sales, gross profit, stock or prices.",
      );
    if (["profit", "revenue"].includes(action))
      return answer(
        action === "profit"
          ? "Session gross profit · " + usd(profit)
          : "Session sales · " + usd(revenue),
      );
    if (["stock", "price"].includes(action))
      return answer(
        [...items]
          .filter(([k]) => !product || product === k)
          .map(
            ([k, v]) =>
              k + " · " + (action === "stock" ? v[0] + " units" : usd(v[2])),
          )
          .join("\n"),
      );
    mode = action;
    answer("Review this " + mode + " before approving.");
    $("product").replaceChildren(
      ...[...items.keys()].map((k) => new Option(k, k)),
    );
    $("product").value = product;
    $("qty").value = units;
    $("money").firstChild.textContent =
      mode === "sale" ? "Selling price ($)" : "Unit cost ($)";
    $("edit").hidden = false;
    price();
  } catch {
    if (id === revision) answer("Claude unavailable. Try again later.");
  }
};
for (const [q, action, product = "", units = 0] of [
  ["Sell 2 green tea", "sale", "Green tea", 2],
  ["Restock 5 honey", "restock", "Honey", 5],
  ["Show stock", "stock"],
  ["Gross profit", "profit"],
  ["Show sales", "revenue"],
  ["Show prices", "price"],
]) {
  examples.set(q.toLowerCase(), { action, product, units });
  const b = document.createElement("button");
  b.textContent = q;
  b.onclick = () => {
    $("q").value = q;
    $("ask").requestSubmit();
  };
  $("ideas").append(b, " ");
}
on("photo", () => {
  $("invoice").open = true;
  $("invoice").scrollIntoView();
});
on("reset", () => location.reload());
const Speech = window.SpeechRecognition || window.webkitSpeechRecognition;
$("voice").hidden = !Speech;
on("voice", () => {
  const s = new Speech();
  s.onresult = (e) => {
    $("q").value = e.results[0][0].transcript;
  };
  s.onerror = () => answer("Dictation unavailable. Please type.");
  s.start();
});
display();
