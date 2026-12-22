// Sale bell (#1192 WP05): a short cash-register ring when a counter sale has
// just been committed and paid. The server marks the receipt (JustSold) once,
// for the sign-in that made the sale; this script rings at most once per order
// in this browser, so the back button or a second tab stays quiet. It is a
// different sound from the online-order bell (pickup-alert.js).
//
// Browsers only play sound after the person has used the page. When this
// receipt opens straight after the sale, some browsers (most phones) still
// block it: the page then says so and offers a button, and never claims a
// sound was played.
(() => {
    const panel = document.getElementById("sale-bell");
    if (!panel) return;
    const Ctx = window.AudioContext || window.webkitAudioContext;
    const status = document.getElementById("sale-bell-status");
    const play = document.getElementById("sale-bell-play");
    const mute = document.getElementById("sale-bell-mute");
    const scope = panel.dataset.scope || "";
    const pref = "aumkeeper.saleSound." + scope;
    const rung = "aumkeeper.saleRung." + scope + "." + panel.dataset.order;
    const kept = new Map(); // used when browser storage is unavailable
    const get = (k) => { try { return localStorage.getItem(k) ?? kept.get(k) ?? null; } catch { return kept.get(k) ?? null; } };
    const set = (k, v) => { kept.set(k, v); try { localStorage.setItem(k, v); } catch { /* this page only */ } };
    if (!Ctx) {
        panel.hidden = false;
        status.textContent = "This browser can't play the sale sound.";
        mute.hidden = true;
        return;
    }

    function kaching(audio) {
        const t = audio.currentTime + 0.02;
        // "Ka": a short, dry click of noise.
        const noise = audio.createBuffer(1, Math.floor(audio.sampleRate * 0.05), audio.sampleRate);
        const data = noise.getChannelData(0);
        for (let i = 0; i < data.length; i++) data[i] = (Math.random() * 2 - 1) * (1 - i / data.length);
        const click = audio.createBufferSource();
        const clickGain = audio.createGain();
        click.buffer = noise;
        clickGain.gain.value = 0.35;
        click.connect(clickGain).connect(audio.destination);
        click.start(t);
        // "Ching": two bright, quick bell strikes.
        for (const [freq, delay, len] of [[2093, 0.06, 0.55], [2637, 0.13, 0.9]]) {
            for (const [ratio, peak] of [[1, 0.32], [2.4, 0.08]]) {
                const o = audio.createOscillator();
                const g = audio.createGain();
                const s = t + delay;
                o.frequency.value = freq * ratio;
                g.gain.setValueAtTime(0, s);
                g.gain.linearRampToValueAtTime(peak, s + 0.005);
                g.gain.exponentialRampToValueAtTime(0.001, s + len);
                o.connect(g).connect(audio.destination);
                o.start(s);
                o.stop(s + len + 0.02);
            }
        }
    }

    // Each try to ring gets a number. A newer try, or muting, makes an
    // older one that is still waiting for the browser do nothing.
    let audio, attempt = 0;
    const muted = () => get(pref) === "off";

    function show(message, offerPlay) {
        panel.hidden = false;
        status.textContent = message;
        play.hidden = !offerPlay;
    }

    // The order counts as heard only after its sound has been scheduled.
    async function ring(tapped) {
        const mine = ++attempt;
        const blocked = tapped ? "This browser did not allow sound." :
            "This browser blocked the sale sound. Tap Play sale sound, or keep sound on and tap the page once each time.";
        // Offer the button before waiting: a browser that blocks sound can
        // leave resume() pending until the person taps.
        show("If you don't hear the sale sound, tap Play sale sound.", true);
        try {
            audio = audio || new Ctx();
            await audio.resume();
            if (mine !== attempt || muted()) return;
            if (!tapped && get(rung)) { show("Sale sound played.", false); return; } // another tab rang it
            if (audio.state !== "running") { show(blocked, true); return; }
            kaching(audio);
        } catch {
            if (mine === attempt) show(blocked, true);
            return;
        }
        set(rung, String(Date.now()));
        show(tapped ? "Sale sound played. Tap the sale page once after opening it so this browser allows sound." : "Sale sound played.", false);
    }

    mute.addEventListener("click", () => {
        const off = !muted();
        attempt++;
        set(pref, off ? "off" : "on");
        mute.textContent = off ? "Turn sale sound on" : "Turn sale sound off";
        show(off ? "Sale sound is off on this device." : "Sale sound is on for this device.", !off && !get(rung));
    });
    play.addEventListener("click", () => ring(true));

    if (muted()) {
        mute.textContent = "Turn sale sound on";
        show("Sale sound is off on this device.", false);
        return;
    }
    if (get(rung)) return; // already rang for this sale in this browser
    ring(false);
})();
