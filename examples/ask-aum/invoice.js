const $ = (id) => document.getElementById(id),
  on = (id, f) => ($(id).onclick = f),
  notice = (s) => ($("msg").textContent = s);
function closeDraft() {
  $("draft").hidden = true;
  $("lines").replaceChildren();
  notice("");
}
$("raw").oninput = closeDraft;
on("sample", () => {
  closeDraft();
  $("raw").value = "Green tea 12 $3.50\nHoney 6 $5.25\nOat milk 8 $2.00";
  $("parse").click();
});
function line(name = "", qty = "", cost = "") {
  let a = document.createElement("article");
  a.innerHTML =
    '<input aria-label="Product"><input aria-label="Quantity" type=number min=1 max=99999><input aria-label="Unit cost" type=number min=0 step=.01 max=999999><button aria-label="Remove line">×</button>';
  [name, qty, cost].forEach((v, i) => {
    a.children[i].value = v;
    a.children[i].required = true;
  });
  a.lastChild.onclick = () => {
    a.remove();
    calc();
  };
  $("lines").append(a);
  calc();
}
function calc() {
  let sum = 0,
    rows = [...$("lines").children],
    ok = rows.length > 0;
  for (let a of rows) {
    let [n, q, c] = a.children;
    ok =
      ok && n.value.trim().length > 0 && q.checkValidity() && c.checkValidity();
    sum += q.value * Math.round(c.value * 100);
  }
  $("save").disabled = !ok;
  $("total").textContent = ok ? "$" + (sum / 100).toFixed(2) : "Check fields";
  return ok;
}
$("lines").oninput = calc;
on("add", () => line());
on("cancel", closeDraft);
on("parse", () => {
  closeDraft();
  $("draft").hidden = false;
  for (let s of $("raw")
    .value.split("\n")
    .map((x) => x.trim())
    .filter(Boolean)) {
    let m = s.match(
      /^(.+?)\s+(\d+)\s+(?:x\s*|@\s*)?\$?([\d.]+)(?:\s+\$?[\d.]+)?$/i,
    );
    if (m) line(...m.slice(1));
    else line(s);
  }
  if (!$("lines").children.length) line();
  notice("Check quantities and remove any headers or totals.");
  $("draft").scrollIntoView({ block: "nearest" });
});
$("file").onchange = async (e) => {
  let f = e.target.files[0];
  if (!f) return;
  e.target.value = "";
  closeDraft();
  notice("Reading photo…");
  $("parse").disabled = true;
  try {
    let im = await createImageBitmap(f),
      c = document.createElement("canvas"),
      r = Math.min(1, 2100 / Math.max(im.width, im.height));
    c.width = im.width * r;
    c.height = im.height * r;
    c.getContext("2d").drawImage(im, 0, 0, c.width, c.height);
    let res = await fetch("/scan", {
      method: "POST",
      body: await new Promise((done) => c.toBlob(done, "image/jpeg", 0.94)),
    });
    if (!res.ok) throw Error();
    closeDraft();
    $("raw").value = await res.text();
    notice(
      $("raw").value.trim()
        ? "Check the extracted text, then review the draft."
        : "No text found. Try a clearer photo.",
    );
  } catch {
    notice("Could not read photo. Try a JPEG or type the lines.");
  } finally {
    $("parse").disabled = false;
  }
};
