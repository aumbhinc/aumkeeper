(() => {
    const panel = document.getElementById("pickup-alert");
    if (!panel) return;

    const button = document.getElementById("pickup-alert-toggle");
    const status = document.getElementById("pickup-alert-status");
    const action = document.getElementById("pickup-action");
    const count = document.getElementById("pickup-action-count");
    const Audio = window.AudioContext || window.webkitAudioContext;
    const endpoint = "/dashboard/pickup-alert?summary=1&workspace=" + encodeURIComponent(panel.dataset.workspace);
    let audio, latest;
    let enabled = false;
    panel.hidden = !Audio;

    function chime() {
        [660, 880].forEach((frequency, index) => {
            const start = audio.currentTime + index * 0.17;
            const tone = audio.createOscillator();
            const volume = audio.createGain();
            tone.frequency.value = frequency;
            volume.gain.setValueAtTime(0, start);
            volume.gain.linearRampToValueAtTime(0.16, start + 0.025);
            volume.gain.exponentialRampToValueAtTime(0.001, start + 0.24);
            tone.connect(volume).connect(audio.destination);
            tone.start(start);
            tone.stop(start + 0.25);
        });
    }

    function setSound(on, message) {
        enabled = on;
        button.textContent = on ? "Turn sound off" : "Enable sound";
        status.textContent = message;
    }

    async function poll() {
        const request = new AbortController();
        const timeout = setTimeout(() => request.abort(), 8000);
        try {
            const response = await fetch(endpoint, {
                headers: { Accept: "application/json" },
                signal: request.signal
            });
            if (response.redirected || response.status === 401 || response.status === 403) {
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
            if (enabled) {
                status.textContent = "Listening for new pickup orders.";
                if (hasNewOrder && audio.state === "running") chime();
            }
        } catch {
            if (enabled) status.textContent = "Unable to check for orders. Retrying…";
        } finally {
            clearTimeout(timeout);
        }
        setTimeout(poll, 10000);
    }

    button.addEventListener("click", async () => {
        if (enabled) {
            setSound(false, "Pickup order sound is off.");
            return;
        }
        button.disabled = true;
        try {
            audio ??= new Audio();
            await audio.resume();
            setSound(true, "Listening for new pickup orders.");
        } catch {
            setSound(false, "Sound is unavailable in this browser.");
        } finally {
            button.disabled = false;
        }
    });
    poll();
})();
