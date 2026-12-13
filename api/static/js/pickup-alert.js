(() => {
    const panel = document.getElementById("pickup-alert");
    const button = document.getElementById("pickup-alert-toggle");
    const status = document.getElementById("pickup-alert-status");
    const orders = document.getElementById("pickup-alert-link");
    const Audio = window.AudioContext || window.webkitAudioContext;
    if (!panel || !Audio) return;

    const endpoint = "/dashboard/pickup-alert?workspace=" + encodeURIComponent(panel.dataset.workspace);
    let audio, timer, latest;
    let generation = 0;
    let enabled = false;
    panel.hidden = false;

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

    function stop(message) {
        enabled = false;
        generation++;
        latest = undefined;
        clearTimeout(timer);
        button.textContent = "Enable sound";
        status.textContent = message;
    }

    async function poll(current) {
        const request = new AbortController();
        const timeout = setTimeout(() => request.abort(), 8000);
        try {
            const response = await fetch(endpoint, {
                headers: { Accept: "application/json" },
                signal: request.signal
            });
            if (current !== generation) return;
            if (response.redirected || response.status === 401 || response.status === 403) {
                stop("Reload the dashboard to enable pickup sounds.");
                return;
            }
            if (!response.ok) throw new Error("Unable to check for orders");
            const number = await response.json();
            if (current !== generation) return;
            if (latest !== undefined && number > latest) {
                orders.hidden = false;
                if (audio.state === "running") chime();
            }
            latest = number;
            status.textContent = orders.hidden ? "Listening for new pickup orders." : "New pickup order received.";
        } catch {
            if (current === generation) status.textContent = "Unable to check for orders. Retrying…";
        } finally {
            clearTimeout(timeout);
        }
        if (current === generation) timer = setTimeout(() => poll(current), 10000);
    }

    button.addEventListener("click", async () => {
        if (enabled) {
            stop("Pickup order sound is off.");
            return;
        }
        button.disabled = true;
        try {
            audio ??= new Audio();
            await audio.resume();
            enabled = true;
            button.textContent = "Turn sound off";
            status.textContent = "Checking for pickup orders…";
            await poll(generation);
        } catch {
            stop("Sound is unavailable in this browser.");
        } finally {
            button.disabled = false;
        }
    });
})();
