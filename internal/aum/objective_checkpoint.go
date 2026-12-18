package aum

// Checkpoints for long-running objective steps (#917). A step whose tool
// does its work in several stages saves its progress after each stage on
// its own row of aum_objective_tasks. When the step is run again, after a
// crash, a restart or a retry, the tool reads the last checkpoint and starts
// after it, so a stage that finished is not done again.
//
// The rules:
//
//   - Only the engine makes a Checkpointer, from the task it dispatched, and
//     hands it to the tool through the context. A tool cannot name another
//     task, objective or business: every read and write is scoped to the
//     workspace, the objective and the task.
//   - Only the dispatch that holds the task may save: the task must still be
//     running at that attempt, as for Complete. A dispatch that was taken
//     over or cancelled gets ErrStale and should stop.
//   - Checkpoints do not change when a step runs. A step that succeeded is
//     never run again (the executor's record answers it), and a step cut off
//     by a crash is run again only if its tool is Rerunnable. The stage that
//     was underway at the crash runs again, so each stage must itself be
//     safe to repeat; the stages before it are not repeated.
//   - Outside an objective (a tool called directly through the executor)
//     there is no Checkpointer: nothing is saved and every stage runs.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"
)

// Checkpoint is the progress a step saved last.
type Checkpoint struct {
	// Stage names the last stage that finished.
	Stage string `json:"stage"`
	// Data is what that stage left for the next one; it may be empty.
	Data    json.RawMessage `json:"data,omitempty"`
	SavedAt time.Time       `json:"saved_at"`
}

// CheckpointStore keeps checkpoints. PGObjectives implements it; the engine
// hands steps a Checkpointer only when its Store does.
//
// SaveCheckpoint stores c only if the task is still running at attempt;
// otherwise it returns ErrStale. LoadCheckpoint returns ok false when no
// stage was saved, and ErrNotFound for a task that is not in that objective
// and business.
type CheckpointStore interface {
	SaveCheckpoint(ctx context.Context, workspaceID int, objectiveID, taskID int64, attempt int, c Checkpoint) error
	LoadCheckpoint(ctx context.Context, workspaceID int, objectiveID, taskID int64) (c Checkpoint, ok bool, err error)
}

var _ CheckpointStore = (*PGObjectives)(nil)

// ErrBadCheckpoint is a checkpoint the store will not keep: a stage name
// that is not lowercase letters, digits and underscores (up to 64,
// starting with a letter), or data that is not JSON or is over MaxInput.
var ErrBadCheckpoint = errors.New("aum: invalid checkpoint")

var stagePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// Checkpointer saves and reads one dispatched step's progress. A nil
// Checkpointer, as a tool gets outside an objective, saves nothing and has
// nothing saved.
type Checkpointer struct {
	store       CheckpointStore
	workspaceID int
	objectiveID int64
	taskID      int64
	attempt     int
	now         func() time.Time
}

type checkpointKey struct{}

// CheckpointerFrom returns the Checkpointer of the objective step running
// under ctx, or nil when the tool is not running as an objective step.
func CheckpointerFrom(ctx context.Context) *Checkpointer {
	c, _ := ctx.Value(checkpointKey{}).(*Checkpointer)
	return c
}

// withCheckpoints gives the step's tool a Checkpointer for task t, when the
// engine's store keeps checkpoints.
func (e *Engine) withCheckpoints(ctx context.Context, workspaceID int, t Task) context.Context {
	cs, ok := e.Store.(CheckpointStore)
	if !ok {
		return ctx
	}
	return context.WithValue(ctx, checkpointKey{}, &Checkpointer{
		store: cs, workspaceID: workspaceID, objectiveID: t.ObjectiveID, taskID: t.ID, attempt: t.Attempts, now: e.now,
	})
}

// Last returns the step's last checkpoint; ok is false when none was saved.
func (c *Checkpointer) Last(ctx context.Context) (Checkpoint, bool, error) {
	if c == nil {
		return Checkpoint{}, false, nil
	}
	return c.store.LoadCheckpoint(ctx, c.workspaceID, c.objectiveID, c.taskID)
}

// Save records that stage finished, with the data the next stage needs.
// It returns ErrStale when this dispatch no longer holds the step.
func (c *Checkpointer) Save(ctx context.Context, stage string, data json.RawMessage) error {
	if !stagePattern.MatchString(stage) || len(data) > MaxInput || (len(data) > 0 && !json.Valid(data)) {
		return ErrBadCheckpoint
	}
	if c == nil {
		return nil
	}
	return c.store.SaveCheckpoint(ctx, c.workspaceID, c.objectiveID, c.taskID, c.attempt,
		Checkpoint{Stage: stage, Data: data, SavedAt: c.now()})
}

// Stage is one stage of a step that takes several.
type Stage struct {
	Name string
	// Run does the stage's work from the state the stage before left (the
	// state RunStages was given, for the first) and returns the state for
	// the next stage, which is what the checkpoint keeps.
	Run func(ctx context.Context, state json.RawMessage) (json.RawMessage, error)
}

// msgCheckpointMismatch is shown when a saved stage is not one of the
// step's stages, as after the tool changed its stages between runs.
const msgCheckpointMismatch = "This step's saved progress does not match how it runs now, so it was not run again. Check what was done before asking again."

// RunStages runs stages in order and saves a checkpoint after each one. Run
// again for the same step, it starts after the last saved stage, from that
// stage's state, so no finished stage is repeated. It returns the last
// stage's state. Outside an objective every stage runs and nothing is saved.
func RunStages(ctx context.Context, state json.RawMessage, stages ...Stage) (json.RawMessage, error) {
	seen := make(map[string]bool, len(stages))
	for _, s := range stages {
		if !stagePattern.MatchString(s.Name) || seen[s.Name] || s.Run == nil {
			return nil, fmt.Errorf("%w: stage %q", ErrBadCheckpoint, s.Name)
		}
		seen[s.Name] = true
	}
	cp := CheckpointerFrom(ctx)
	last, ok, err := cp.Last(ctx)
	if err != nil {
		return nil, err
	}
	start := 0
	if ok {
		start = -1
		for i, s := range stages {
			if s.Name == last.Stage {
				start = i + 1
			}
		}
		if start < 0 {
			return nil, &Failure{Message: msgCheckpointMismatch}
		}
		state = last.Data
	}
	for _, s := range stages[start:] {
		next, err := s.Run(ctx, state)
		if err != nil {
			return nil, err
		}
		if err := cp.Save(ctx, s.Name, next); err != nil {
			return nil, err
		}
		state = next
	}
	return state, nil
}

// SaveCheckpoint implements CheckpointStore.
func (s *PGObjectives) SaveCheckpoint(ctx context.Context, ws int, objectiveID, taskID int64, attempt int, c Checkpoint) error {
	if !stagePattern.MatchString(c.Stage) || len(c.Data) > MaxInput || (len(c.Data) > 0 && !json.Valid(c.Data)) {
		return ErrBadCheckpoint
	}
	var data []byte
	if len(c.Data) > 0 {
		data = c.Data
	}
	tag, err := s.Pool.Exec(ctx, `UPDATE aum_objective_tasks SET checkpoint_stage = $5, checkpoint = $6::jsonb,
		checkpoint_at = $7, updated_at = $7
		WHERE workspace_id = $1 AND objective_id = $2 AND id = $3 AND attempts = $4 AND status = 'running'`,
		ws, objectiveID, taskID, attempt, c.Stage, data, c.SavedAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrStale
	}
	return nil
}

// LoadCheckpoint implements CheckpointStore.
func (s *PGObjectives) LoadCheckpoint(ctx context.Context, ws int, objectiveID, taskID int64) (Checkpoint, bool, error) {
	var (
		c    Checkpoint
		data []byte
		at   *time.Time
	)
	err := s.Pool.QueryRow(ctx, `SELECT checkpoint_stage, checkpoint, checkpoint_at FROM aum_objective_tasks
		WHERE workspace_id = $1 AND objective_id = $2 AND id = $3`, ws, objectiveID, taskID).Scan(&c.Stage, &data, &at)
	if errors.Is(err, pgx.ErrNoRows) {
		return Checkpoint{}, false, ErrNotFound
	}
	if err != nil || c.Stage == "" {
		return Checkpoint{}, false, err
	}
	if len(data) > 0 {
		c.Data = data
	}
	if at != nil {
		c.SavedAt = *at
	}
	return c, true, nil
}
