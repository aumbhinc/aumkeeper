(() => {
    const panel = document.getElementById("pickup-alert");
    if (!panel) return;

    const button = document.getElementById("pickup-alert-toggle");
    const test = document.getElementById("pickup-alert-test");
    const status = document.getElementById("pickup-alert-status");
    const action = document.getElementById("pickup-action");
    const count = document.getElementById("pickup-action-count");
    const Audio = window.AudioContext || window.webkitAudioContext;
    const endpoint = "/dashboard/pickup-alert?summary=1&workspace=" + encodeURIComponent(panel.dataset.workspace);
    let audio, latest, timer;
    let enabled = false;
    let pending = false;
    let polling = false;
    let expired = false;
    let unlocking = false;
    panel.hidden = !Audio;

    function chime() {
        [660, 880, 1047].forEach((frequency, index) => {
            const start = audio.currentTime + 0.02 + index * 0.22;
            const tone = audio.createOscillator();
            const volume = audio.createGain();
            tone.frequency.value = frequency;
            volume.gain.setValueAtTime(0, start);
            volume.gain.linearRampToValueAtTime(0.3, start + 0.025);
            volume.gain.exponentialRampToValueAtTime(0.001, start + 0.24);
            tone.connect(volume);
            volume.connect(audio.destination);
            tone.start(start);
            tone.stop(start + 0.25);
        });
    }

    function setSound(on, message) {
        enabled = on;
        if (!on) pending = false;
        test.hidden = !on;
        button.textContent = on ? "Turn sound off" : "Enable sound";
        status.textContent = message;
    }

    function updateSound() {
        if (!enabled || unlocking) return;
        if (audio.state !== "running") {
            status.textContent = "Sound is paused. Tap Test sound to resume it.";
            return;
        }
        status.textContent = "Listening for new pickup orders.";
        if (pending) {
            chime();
            pending = false;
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
                setSound(false, "Reload the dashboard to resume pickup alerts.");
                button.disabled = true;
                return;
            }
            if (!response.ok) throw new Error("Unable to check for orders");
            const alert = await response.json();
            const message = alert.open === 1 ? "1 pickup order needs attention" : alert.open + " pickup orders need attention";
            if (count.textContent !== message) count.textContent = message;
            action.hidden = alert.open === 0;
            const hasNewOrder = latest !== undefined && alert.latest > latest;
            latest = alert.latest;
            if (enabled && hasNewOrder) pending = true;
            updateSound();
        } catch {
            if (enabled) status.textContent = "Unable to check for orders. Retrying…";
        } finally {
            clearTimeout(timeout);
            polling = false;
        }
        timer = setTimeout(poll, 10000);
    }

    async function playTest() {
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
            setSound(true, "Listening for new pickup orders.");
            pending = true;
        } catch {
            if (!expired) setSound(false, "Sound is unavailable in this browser.");
        } finally {
            unlocking = false;
            updateSound();
            button.disabled = expired;
            test.disabled = expired;
        }
    }

    button.addEventListener("click", () => {
        if (enabled) {
            setSound(false, "Pickup order sound is off.");
        } else {
            playTest();
        }
    });
    test.addEventListener("click", playTest);
    document.addEventListener("visibilitychange", () => {
        if (document.visibilityState === "visible") {
            updateSound();
            poll();
        }
    });
    poll();
})();
