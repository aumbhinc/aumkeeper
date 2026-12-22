package handlers

// Consented task timing for Operation Aum Direct (#1223, S0 #1224). A
// person running a usability session opens /measure, reads what is and
// isn't recorded, enters a participant code (P1, P2, ...) and agrees. A
// cookie holding only that code turns on the small timing bar
// (/static/js/task-timing.js) on app pages; each finished or abandoned
// attempt is posted to /measure/record. Stopping the session clears the
// cookie. The founder reads the medians on /admin/growth.

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"strconv"
	"time"

	"aumkeeper/internal/growth"
)

// TaskTimingCookie holds the participant code while a session is on. It
// is readable by the page script on purpose: it only tells the bar to show.
const TaskTimingCookie = "ak_measure"

// taskTimingSession is how long a session stays on without being stopped.
const taskTimingSession = 4 * time.Hour

// TaskTimingHandler serves /measure and its actions. Unless Enabled (the
// TASK_TIMING=on setting, meant for staging), every route answers 404, so
// owners in production can't start a session or record runs.
type TaskTimingHandler struct {
	Record  func(ctx context.Context, run growth.TaskRun) error
	Enabled bool
}

// NewTaskTimingHandler returns the handler, switched on or off.
func NewTaskTimingHandler(enabled bool, record func(ctx context.Context, run growth.TaskRun) error) *TaskTimingHandler {
	return &TaskTimingHandler{Record: record, Enabled: enabled}
}

// off answers 404 while task timing is switched off.
func (h *TaskTimingHandler) off(w http.ResponseWriter, r *http.Request) bool {
	if h.Enabled {
		return false
	}
	http.NotFound(w, r)
	return true
}

// ClearTaskTimingCookie ends any task-timing session, for sign-out, so the
// next person on a shared device isn't measured under someone else's
// consent.
func ClearTaskTimingCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{Name: TaskTimingCookie, Path: "/", MaxAge: -1, Secure: true, SameSite: http.SameSiteStrictMode})
}

// Participant returns the code of the session this request belongs to, or
// "" when no valid session is on.
func taskTimingParticipant(r *http.Request) string {
	c, err := r.Cookie(TaskTimingCookie)
	if err != nil || !growth.ValidParticipant(c.Value) {
		return ""
	}
	return c.Value
}

// Page shows the consent and the session state (GET /measure).
func (h *TaskTimingHandler) Page(w http.ResponseWriter, r *http.Request) {
	if h.off(w, r) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	p := taskTimingParticipant(r)
	body := ""
	switch {
	case p != "":
		body = fmt.Sprintf(`<p class="ok" role="status">Measuring is on for <strong>%s</strong>. A small timing bar is at the bottom of every page. Pick a task there, press Start, do the task the usual way, then press Done, or Give up if you stop.</p>
  <p><a href="/dashboard">Go to the dashboard</a></p>
  <form method="POST" action="/measure/stop"><button type="submit">Stop measuring</button></form>`, html.EscapeString(p))
	default:
		problem := ""
		if r.URL.Query().Get("problem") == "1" {
			problem = `<p class="err" role="alert">Enter a participant code like P1 and tick the box to agree.</p>`
		}
		body = problem + `<form method="POST" action="/measure/start">
    <label for="participant">Participant code</label>
    <input id="participant" name="participant" required pattern="P[0-9]{1,3}" placeholder="P1" autocomplete="off" inputmode="text" maxlength="4">
    <p class="hint">P followed by a number. Never a name.</p>
    <label class="tick"><input type="checkbox" name="consent" value="yes" required> I agree to have my tasks timed as described above.</label>
    <button type="submit">Start measuring</button>
  </form>`
	}
	fmt.Fprintf(w, `<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <meta name="robots" content="noindex">
  <title>Task timing · AumKeeper</title>
  <style>
    body{margin:0;font:1rem/1.5 system-ui,sans-serif;color-scheme:light dark}
    main{box-sizing:border-box;max-width:40rem;margin:auto;padding:1rem}
    label{display:block;font-weight:600;margin-top:1rem}
    input[type=text],input:not([type]){font:inherit;min-height:44px;padding:0 .6rem;width:8rem}
    .tick{display:flex;gap:.6rem;align-items:center;font-weight:400;min-height:44px}
    .tick input{width:24px;height:24px}
    button{font:inherit;min-height:44px;padding:0 1.2rem;margin-top:1rem;cursor:pointer}
    a{display:inline-flex;align-items:center;min-height:44px}
    .hint{margin:.2rem 0 0;font-size:.9rem}
    .err{color:#b00020}
  </style>
</head>
<body>
<main>
  <h1>Task timing</h1>
  <p>This times a few everyday tasks so AumKeeper can be made quicker to use. It is for usability test sessions only.</p>
  <h2>What is recorded</h2>
  <ul>
    <li>Which task, and whether it was finished or given up</li>
    <li>How long it took, how many taps or clicks, and how many error messages appeared</li>
    <li>The participant code you enter, such as P1</li>
  </ul>
  <h2>What is never recorded</h2>
  <ul>
    <li>Your name, email, business or account</li>
    <li>Anything you type, the pages you visit or what is on the screen</li>
  </ul>
  <p>Measuring stops when you press Stop measuring, sign out, or after four hours. Timed results are deleted after %d days.</p>
  %s
</main>
</body>
</html>`, growth.TaskTimingRetentionDays, body)
}

// Start turns a session on (POST /measure/start).
func (h *TaskTimingHandler) Start(w http.ResponseWriter, r *http.Request) {
	if h.off(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1024)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	p := r.PostFormValue("participant")
	if !growth.ValidParticipant(p) || r.PostFormValue("consent") != "yes" {
		http.Redirect(w, r, "/measure?problem=1", http.StatusSeeOther)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: TaskTimingCookie, Value: p, Path: "/", MaxAge: int(taskTimingSession / time.Second),
		Secure: true, SameSite: http.SameSiteStrictMode})
	http.Redirect(w, r, "/measure", http.StatusSeeOther)
}

// Stop turns the session off (POST /measure/stop).
func (h *TaskTimingHandler) Stop(w http.ResponseWriter, r *http.Request) {
	if h.off(w, r) {
		return
	}
	ClearTaskTimingCookie(w)
	http.Redirect(w, r, "/measure", http.StatusSeeOther)
}

// RecordRun stores one attempt (POST /measure/record). Without a session
// nothing is stored, so a page can never measure someone who didn't agree.
func (h *TaskTimingHandler) RecordRun(w http.ResponseWriter, r *http.Request) {
	if h.off(w, r) {
		return
	}
	p := taskTimingParticipant(r)
	if p == "" {
		http.Error(w, "No measuring session", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1024)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	num := func(k string) (int, bool) {
		n, err := strconv.Atoi(r.PostFormValue(k))
		return n, err == nil
	}
	attempt, ok1 := num("attempt")
	ms, ok2 := num("duration_ms")
	taps, ok3 := num("taps")
	errs, ok4 := num("errors")
	outcome := r.PostFormValue("outcome")
	run := growth.TaskRun{
		Participant: p, Task: r.PostFormValue("task"), Method: r.PostFormValue("method"),
		Attempt: attempt, Finished: outcome == "finished",
		Duration: time.Duration(ms) * time.Millisecond, Taps: taps, Errors: errs,
	}
	if !ok1 || !ok2 || !ok3 || !ok4 || (outcome != "finished" && outcome != "abandoned") || run.Validate() != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	if h.Record == nil {
		http.Error(w, "Task timing unavailable", http.StatusServiceUnavailable)
		return
	}
	if err := h.Record(r.Context(), run); err != nil {
		http.Error(w, "Task timing unavailable", http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
