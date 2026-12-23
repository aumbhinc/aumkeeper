package aum

// Step evidence (#918). A tool says what it checked, not just that it ran:
// while it runs (or verifies), it calls NoteEvidence with what it looked
// at, what it found and which records it read. The executor keeps that with
// the run, so a replayed run answers with the same evidence, and the
// objective keeps it on the step and on the step's line of the audit trail.
//
// Evidence is only ever what a tool reports from the records it read. A
// step that finished with none is shown as having run with nothing
// verified (VerificationNone), never as verified.

import (
	"context"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

// Evidence is one fact a step checked.
type Evidence struct {
	// Check is what was checked, in plain words.
	Check string `json:"check"`
	// Observed is what the tool found.
	Observed string `json:"observed"`
	// Sources are the records read, as kind:id (product:12, sale_draft:7).
	Sources []string `json:"sources,omitempty"`
}

// Limits on the evidence of one run. Anything past them is cut, not
// refused: evidence never fails a step.
const (
	MaxEvidence       = 20
	maxEvidenceCheck  = 200
	maxEvidenceSeen   = 500
	maxEvidenceSource = 20
)

// How a step's result was checked, as the objective reports it.
const (
	// VerificationChecked: the step finished and reported what it checked.
	VerificationChecked = "verified"
	// VerificationNone: the step finished but its tool reported nothing it
	// checked. It ran; nothing about its result was verified.
	VerificationNone = "nothing_verified"
	// VerificationNotDone: the step has not finished successfully.
	VerificationNotDone = "not_done"
)

// Source names a record for Evidence.Sources.
func Source(kind string, id int64) string {
	return kind + ":" + strconv.FormatInt(id, 10)
}

var sourcePattern = regexp.MustCompile(`^[a-z][a-z_]{0,31}:[0-9]{1,19}$`)

type evidenceKey struct{}

// evidenceLog collects what one run notes.
type evidenceLog struct {
	mu    sync.Mutex
	items []Evidence
}

func withEvidence(ctx context.Context, l *evidenceLog) context.Context {
	return context.WithValue(ctx, evidenceKey{}, l)
}

// NoteEvidence records facts a tool checked during this run. Outside a run
// of the executor it does nothing. A run that fails keeps none of it.
func NoteEvidence(ctx context.Context, ev ...Evidence) {
	l, _ := ctx.Value(evidenceKey{}).(*evidenceLog)
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.items = append(l.items, ev...)
}

func (l *evidenceLog) list() []Evidence {
	l.mu.Lock()
	defer l.mu.Unlock()
	return CleanEvidence(l.items)
}

// CleanEvidence trims evidence to its limits: an item without a check is
// dropped, long text is cut, malformed sources are dropped. It returns nil
// when nothing is left.
func CleanEvidence(in []Evidence) []Evidence {
	var out []Evidence
	for _, e := range in {
		if len(out) == MaxEvidence {
			break
		}
		e.Check = clip(e.Check, maxEvidenceCheck)
		e.Observed = clip(e.Observed, maxEvidenceSeen)
		if e.Check == "" {
			continue
		}
		var src []string
		for _, s := range e.Sources {
			if len(src) == maxEvidenceSource {
				break
			}
			if sourcePattern.MatchString(s) {
				src = append(src, s)
			}
		}
		e.Sources = src
		out = append(out, e)
	}
	return out
}

// clip trims s and cuts it to at most n runes, keeping valid UTF-8.
func clip(s string, n int) string {
	s = strings.TrimSpace(strings.ToValidUTF8(s, ""))
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:n-1])) + "…"
}

// evidenceJSON is the stored form: nil (SQL NULL) for none.
func evidenceJSON(ev []Evidence) []byte {
	if len(ev) == 0 {
		return nil
	}
	b, err := json.Marshal(ev)
	if err != nil {
		return nil
	}
	return b
}

// parseEvidence reads the stored form. Unreadable evidence is none: it is
// never turned into a claim.
func parseEvidence(b []byte) []Evidence {
	if len(b) == 0 {
		return nil
	}
	var ev []Evidence
	if json.Unmarshal(b, &ev) != nil {
		return nil
	}
	return CleanEvidence(ev)
}
