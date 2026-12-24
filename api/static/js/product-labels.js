// Local vendor builds: JsBarcode 3.12.1 (Code 128), @zxing/browser 0.1.5 (UMD).
(() => {
  const byId = id => document.getElementById(id);
  const field = byId('barcode');
  const status = byId('barcode-status');
  const scanner = byId('scanner');
  const video = byId('camera-feed');
  const labels = byId('labels');
  const preview = byId('label-preview');
  const sheet = byId('label-sheet');

  function setCode(code) {
    if (!/^[!-~]+$/.test(code) || code.includes(',') || code.length > 64) {
      status.textContent = 'Unsupported barcode. Enter the product code manually.';
      return;
    }
    if (field.value.trim() && field.value.trim() !== code && !confirm('Replace the current barcode?')) return;
    field.value = code;
    status.textContent = '';
    field.dispatchEvent(new Event('change', { bubbles: true }));
  }

  byId('generate-code').onclick = () => {
    // Internal identifier, independent of retail GTIN allocations.
    const digits = Array.from(crypto.getRandomValues(new Uint8Array(12)), n => n % 10);
    setCode('AK' + digits.join(''));
  };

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

  byId('scan-code').onclick = async () => {
    const current = ++session;
    status.textContent = '';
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
          setCode(result.getText());
        }
      });
      if (current === session) controls = active;
      else active.stop();
    } catch {
      if (current !== session) return;
      stop();
      status.textContent = 'Camera unavailable. Allow camera access, use a handheld scanner or type the barcode.';
      field.focus();
    }
  };

  byId('create-labels').onclick = () => {
    const name = byId('name').value.trim();
    const price = byId('price').value.trim();
    const code = field.value.trim().split(/[\s,]+/)[0];
    if (!name || !code) {
      status.textContent = 'Enter a product name and scan, generate or type a barcode first.';
      byId(name ? 'barcode' : 'name').focus();
      return;
    }
    if (price && !/^\d+(\.\d{1,2})?$/.test(price)) {
      status.textContent = 'Check the selling price before printing.';
      byId('price').focus();
      return;
    }
    const svg = preview.querySelector('svg');
    try {
      JsBarcode(svg, code, {format:'CODE128', displayValue:false, width:2, margin:22, marginTop:0, marginBottom:0});
      if (svg.width.baseVal.value > 700) throw new Error('Too dense');
      svg.setAttribute('preserveAspectRatio', 'none');
    } catch {
      status.textContent = 'This barcode cannot fit the label. Use a shorter printable code.';
      return;
    }
    status.textContent = '';
    preview.querySelector('strong').textContent = name;
    // The business's currency symbol (#1334); US dollars when the page names none.
    const symbol = document.documentElement.dataset.currencySymbol || '$';
    preview.querySelector('div').textContent = price ? symbol + Number(price).toFixed(2) : '';
    preview.querySelector('span').textContent = code;
    labels.showModal();
  };
  byId('close-labels').onclick = () => labels.close();
  byId('print-labels').onclick = () => {
    const count = byId('label-count');
    if (!count.reportValidity()) return;
    labels.close();
    sheet.replaceChildren();
    for (let i = 0; i < count.valueAsNumber; i++) {
      const copy = preview.cloneNode(true);
      copy.removeAttribute('id');
      sheet.append(copy);
    }
    document.body.classList.add('print-labels');
    window.print();
  };
  window.addEventListener('afterprint', () => {
    document.body.classList.remove('print-labels');
    sheet.replaceChildren();
  });
})();
