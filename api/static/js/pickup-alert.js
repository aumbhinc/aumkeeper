(() => {
    const panel = document.getElementById("pickup-alert");
    if (!panel) return;

    const button = document.getElementById("pickup-alert-toggle");
    const test = document.getElementById("pickup-alert-test");
    const status = document.getElementById("pickup-alert-status");
    const action = document.getElementById("pickup-action");
    const count = document.getElementById("pickup-action-count");
    const orderBadges = document.querySelectorAll("[data-pickup-count]");
    const Audio = window.AudioContext || window.webkitAudioContext;
    const endpoint = "/dashboard/pickup-alert?summary=1&workspace=" + encodeURIComponent(panel.dataset.workspace);
    const preference = "aumkeeper.pickupSound." + panel.dataset.workspace;
    const seenKey = "aumkeeper.pickupHeard." + panel.dataset.workspace;
    let audio, timer;
    // The newest order number waiting to be heard (0 for none), and this
    // tab's copy of the heard marker for when browser storage is unavailable.
    let unheard = 0;
    let heardHere;
    let enabled = true;
    try {
        enabled = localStorage.getItem(preference) !== "off";
    } catch {
        // Keep the default when browser storage is unavailable.
    }
    let pending = false;
    let lastReminder = 0;
    let polling = false;
    let expired = false;
    let unlocking = false;
    panel.hidden = !Audio;

    function chime() {
        const start = audio.currentTime + 0.02;
        // An ascending bell phrase with a longer final ring.
        const notes = [
            [587.33, 0, 0.38], [739.99, 0.15, 0.38], [880, 0.30, 0.40],
            [1108.73, 0.45, 0.44], [1174.66, 0.64, 0.75]
        ];
        const bellPartials = [
            [1, 0.54, 1], [2.76, 0.12, 0.48], [4.08, 0.045, 0.28]
        ];

        for (const [frequency, delay, duration] of notes) {
            for (const [ratio, peak, decay] of bellPartials) {
                const strike = start + delay;
                const stop = strike + duration * decay;
                const tone = audio.createOscillator();
                const volume = audio.createGain();
                tone.frequency.value = frequency * ratio;
                volume.gain.setValueAtTime(0, strike);
                volume.gain.linearRampToValueAtTime(peak, strike + 0.012);
                volume.gain.exponentialRampToValueAtTime(0.001, stop);
                tone.connect(volume);
                volume.connect(audio.destination);
                tone.start(strike);
                tone.stop(stop + 0.01);
            }
        }
    }

    // The newest order this browser has rung for, shared by every open
    // dashboard tab (#1192 WP05). Undefined before the first check here;
    // 0 means checked, with no orders yet.
    function readHeard() {
        try {
            const stored = localStorage.getItem(seenKey);
            if (stored !== null) return Math.max(Number(stored) || 0, heardHere || 0);
        } catch { /* this tab only */ }
        return heardHere;
    }

    function markHeard(number) {
        heardHere = Math.max(number, readHeard() || 0);
        try { localStorage.setItem(seenKey, String(heardHere)); } catch { /* this tab only */ }
    }

    function updateOrderBadges(open, message) {
        for (const badge of orderBadges) {
            badge.textContent = open > 99 ? "99+" : String(open);
            badge.hidden = open === 0;
            if (open > 0) {
                badge.closest("a").setAttribute("aria-label", "Orders, " + message);
            } else {
                badge.closest("a").removeAttribute("aria-label");
            }
        }
    }

    function setSound(on, message) {
        enabled = on;
        if (!on) pending = false;
        // unheard is kept: an order nobody heard rings if sound comes back.
        test.hidden = !on;
        button.textContent = on ? "Turn sound off" : "Enable sound";
        status.textContent = message;
    }

    function updateSound() {
        if (!enabled || unlocking) return;
        if (!audio) {
            status.textContent = "Sound is on. Interact with the dashboard or select Test sound to start it.";
            return;
        }
        if (audio.state !== "running") {
            status.textContent = "Sound is paused. Tap Test sound to resume it.";
            return;
        }
        status.textContent = "Listening for new pickup orders.";
        // Another tab may have rung for it while this one could not.
        if (unheard && readHeard() >= unheard) unheard = 0;
        if (pending || unheard) {
            chime();
            // Only now that the sound is scheduled does the order count
            // as heard: a silent tab must not stop an audible one.
            if (unheard) markHeard(unheard);
            pending = false;
            unheard = 0;
        }
    }

    async function poll() {
        if (polling || expired) return;
        polling = true;
        clearTimeout(timer);
        const request = new AbortController();
        const timeout = setTimeout(() => request.abort(), 8000);
        try {
            const response = await fetch(endpoint, {
                headers: { Accept: "application/json" },
                signal: request.signal
            });
            if (response.redirected || response.status === 401 || response.status === 403) {
                expired = true;
                action.hidden = true;
                updateOrderBadges(0, "");
                setSound(false, "Reload the dashboard to resume pickup alerts.");
                button.disabled = true;
                return;
            }
            if (!response.ok) throw new Error("Unable to check for orders");
            const alert = await response.json();
            let message = alert.open === 1 ? "1 pickup order needs attention" : alert.open + " pickup orders need attention";
            const overdue = alert.overdue || 0;
            if (overdue > 0) {
                message += ", " + overdue + " waiting too long";
                // Ring again every few minutes until someone accepts or declines.
                if (enabled && Date.now() - lastReminder >= 5 * 60 * 1000) {
                    pending = true;
                    lastReminder = Date.now();
                }
            } else {
                lastReminder = 0;
            }
            if (count.textContent !== message) count.textContent = message;
            action.hidden = alert.open === 0;
            updateOrderBadges(alert.open, message);
            // One ring per order, not one per tab, and an order that came
            // in while the dashboard was closed or offline rings when it
            // opens again. The first check in a browser only notes where
            // things stand.
            const heard = readHeard();
            if (heard === undefined) markHeard(alert.latest);
            else if (alert.latest > heard) unheard = alert.latest;
            updateSound();
        } catch {
            if (enabled) status.textContent = "Unable to check for orders. Retrying…";
        } finally {
            clearTimeout(timeout);
            polling = false;
        }
        timer = setTimeout(poll, 10000);
    }

    function saveSoundPreference(on) {
        setSound(on, on ? "Starting pickup sound…" : "Pickup order sound is off.");
        try {
            localStorage.setItem(preference, on ? "on" : "off");
        } catch {
            // The preference still applies to this dashboard.
        }
    }

    async function startSound(playSample) {
        if (!enabled || unlocking || expired) return;
        button.disabled = true;
        test.disabled = true;
        unlocking = true;
        try {
            if (!audio) {
                audio = new Audio();
                audio.addEventListener("statechange", updateSound);
            }
            await audio.resume();
            if (expired) return;
            if (playSample) pending = true;
        } catch {
            if (!expired) status.textContent = "Sound could not start. Try Test sound.";
        } finally {
            unlocking = false;
            if (audio) updateSound();
            button.disabled = expired;
            test.disabled = expired;
        }
    }

    setSound(enabled, enabled ? "Sound is on. Interact with the dashboard to start it." : "Pickup order sound is off.");
    button.addEventListener("click", () => {
        saveSoundPreference(!enabled);
        if (enabled) startSound(true);
    });
    test.addEventListener("click", () => startSound(true));
    document.addEventListener("click", (event) => {
        if (Audio && enabled && audio?.state !== "running" &&
            !event.target.closest("#pickup-alert-toggle, #pickup-alert-test")) {
            startSound(false);
        }
    }, true);
    document.addEventListener("visibilitychange", () => {
        if (document.visibilityState === "visible") {
            updateSound();
            poll();
        }
    });
    poll();
})();
