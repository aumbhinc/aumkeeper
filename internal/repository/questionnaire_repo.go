package repository

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Owner questionnaires (#1569). Every read and write by link goes through the
// link's hash, and everything else through a workspace, so an answer can only
// reach the business the link was made for.

var (
	// ErrQuestionnaireLink covers unknown, expired and revoked links alike.
	ErrQuestionnaireLink = errors.New("questionnaire link invalid")
	// ErrQuestionnaireChanged: an answer or the store changed since the page
	// was shown. Nothing was applied.
	ErrQuestionnaireChanged = errors.New("questionnaire or store changed")
	// ErrQuestionnaireFull: too many files.
	ErrQuestionnaireFull = errors.New("too many questionnaire files")
	// ErrNoStore: the business has no online store to change yet.
	ErrNoStore = errors.New("no storefront")
)

// MaxQuestionnaireFiles is how many files one questionnaire may hold.
const MaxQuestionnaireFiles = 16

type Questionnaire struct {
	ID, WorkspaceID int
	Business        string
	Answers         map[string]string
	Revision        int
	CreatedBy       string
	CreatedAt       time.Time
	ExpiresAt       time.Time
	OpenedAt        *time.Time
	SubmittedAt     *time.Time
	NotifiedAt      *time.Time
	AppliedAt       *time.Time
	Revoked         bool
}

type QuestionnaireFile struct {
	ID                    int
	Question, ContentType string
	Data                  []byte // only from File
}

// QuestionnaireRepository stores questionnaires.
type QuestionnaireRepository struct{ pool *pgxpool.Pool }

func NewQuestionnaireRepository(pool *pgxpool.Pool) *QuestionnaireRepository {
	return &QuestionnaireRepository{pool: pool}
}

const questionnaireColumns = `SELECT q.id, q.workspace_id, COALESCE(NULLIF(s.display_name, ''), w.name), q.answers, q.revision, q.created_by_admin_email, q.created_at,
	q.expires_at, q.opened_at, q.submitted_at, q.notified_at, q.applied_at, q.revoked_at IS NOT NULL
	FROM owner_questionnaires q JOIN workspaces w ON w.id = q.workspace_id LEFT JOIN storefronts s ON s.workspace_id = q.workspace_id `

func scanQuestionnaire(row pgx.Row) (q Questionnaire, err error) {
	err = row.Scan(&q.ID, &q.WorkspaceID, &q.Business, &q.Answers, &q.Revision, &q.CreatedBy, &q.CreatedAt, &q.ExpiresAt, &q.OpenedAt, &q.SubmittedAt, &q.NotifiedAt, &q.AppliedAt, &q.Revoked)
	return q, err
}

// linkOpen is true for a link that still works:  its hash,  now.
const linkOpen = `q.token_hash = $1 AND q.revoked_at IS NULL AND q.applied_at IS NULL AND q.expires_at > $2`

// CreateLink gives a business a new link. An unfinished questionnaire keeps
// its answers and photos, and its old link stops working.
func (r *QuestionnaireRepository) CreateLink(ctx context.Context, admin string, ws int, hash []byte, now, expires time.Time) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := tx.QueryRow(ctx, `SELECT id FROM workspaces WHERE id = $1 FOR KEY SHARE`, ws).Scan(&ws); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO owner_questionnaires (workspace_id, token_hash, created_by_admin_email, created_at, expires_at) VALUES ($1, $2, lower($3), $4, $5)
		ON CONFLICT (workspace_id) WHERE applied_at IS NULL DO UPDATE
		SET token_hash = EXCLUDED.token_hash, created_by_admin_email = EXCLUDED.created_by_admin_email, expires_at = EXCLUDED.expires_at, revoked_at = NULL`,
		ws, hash, admin, now, expires); err != nil {
		return fmt.Errorf("create questionnaire link: %w", err)
	}
	if err := audit(ctx, tx, ws, admin, "questionnaire_link", map[string]any{"expires": expires.UTC().Format(time.DateOnly)}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Revoke stops a business's link. What was answered stays.
func (r *QuestionnaireRepository) Revoke(ctx context.Context, admin string, id int, now time.Time) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var ws int
	err = tx.QueryRow(ctx, `UPDATE owner_questionnaires SET revoked_at = COALESCE(revoked_at, $2) WHERE id = $1 AND applied_at IS NULL RETURNING workspace_id`, id, now).Scan(&ws)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if err := audit(ctx, tx, ws, admin, "questionnaire_revoke", map[string]any{}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ByLink reads the questionnaire a link opens and notes the first opening.
func (r *QuestionnaireRepository) ByLink(ctx context.Context, hash []byte, now time.Time) (Questionnaire, error) {
	q, err := scanQuestionnaire(r.pool.QueryRow(ctx, questionnaireColumns+`WHERE `+linkOpen, hash, now))
	if errors.Is(err, pgx.ErrNoRows) {
		return q, ErrQuestionnaireLink
	}
	if err == nil && q.OpenedAt == nil {
		_, err = r.pool.Exec(ctx, `UPDATE owner_questionnaires SET opened_at = $2 WHERE id = $1 AND opened_at IS NULL`, q.ID, now)
	}
	return q, err
}

// Get reads one questionnaire for AumKeeper staff.
func (r *QuestionnaireRepository) Get(ctx context.Context, id int) (Questionnaire, error) {
	q, err := scanQuestionnaire(r.pool.QueryRow(ctx, questionnaireColumns+`WHERE q.id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return q, ErrNotFound
	}
	return q, err
}

// List is the newest questionnaires, for AumKeeper staff.
func (r *QuestionnaireRepository) List(ctx context.Context) ([]Questionnaire, error) {
	rows, err := r.pool.Query(ctx, questionnaireColumns+`ORDER BY q.id DESC LIMIT 100`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Questionnaire, error) { return scanQuestionnaire(row) })
}

// ForOwner is the business's newest submitted questionnaire. ErrNotFound when
// there is none.
func (r *QuestionnaireRepository) ForOwner(ctx context.Context, ws int) (Questionnaire, error) {
	q, err := scanQuestionnaire(r.pool.QueryRow(ctx, questionnaireColumns+`WHERE q.workspace_id = $1 AND q.submitted_at IS NOT NULL ORDER BY q.id DESC LIMIT 1`, ws))
	if errors.Is(err, pgx.ErrNoRows) {
		return q, ErrNotFound
	}
	return q, err
}

// Waiting reports whether the business has answers its owner hasn't applied.
func (r *QuestionnaireRepository) Waiting(ctx context.Context, ws int) (waiting bool, err error) {
	err = r.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM owner_questionnaires WHERE workspace_id = $1 AND submitted_at IS NOT NULL AND applied_at IS NULL)`, ws).Scan(&waiting)
	return waiting, err
}

// Save merges answers into the questionnaire of a link and, with submit, marks
// it finished. first is true only for the submission that finished it.
func (r *QuestionnaireRepository) Save(ctx context.Context, hash []byte, now time.Time, answers map[string]string, submit bool) (first bool, err error) {
	if answers == nil {
		answers = map[string]string{}
	}
	err = r.pool.QueryRow(ctx, `
		WITH was AS (SELECT q.id, q.submitted_at FROM owner_questionnaires q WHERE `+linkOpen+` FOR UPDATE)
		UPDATE owner_questionnaires q SET answers = q.answers || $3::jsonb,
		       revision = q.revision + CASE WHEN q.answers @> $3::jsonb THEN 0 ELSE 1 END,
		       submitted_at = CASE WHEN $4 THEN COALESCE(q.submitted_at, $2) ELSE q.submitted_at END
		FROM was WHERE q.id = was.id RETURNING $4 AND was.submitted_at IS NULL`, hash, now, answers, submit).Scan(&first)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ErrQuestionnaireLink
	}
	if err != nil {
		return false, fmt.Errorf("save questionnaire: %w", err)
	}
	return first, nil
}

// AddFile stores a photo or PDF under a question.
func (r *QuestionnaireRepository) AddFile(ctx context.Context, hash []byte, now time.Time, f QuestionnaireFile) (id int, err error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	var q, ws, n int
	err = tx.QueryRow(ctx, `SELECT q.id, q.workspace_id FROM owner_questionnaires q WHERE `+linkOpen+` FOR UPDATE`, hash, now).Scan(&q, &ws)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrQuestionnaireLink
	}
	if err != nil {
		return 0, err
	}
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM owner_questionnaire_files WHERE questionnaire_id = $1`, q).Scan(&n); err != nil {
		return 0, err
	}
	if n >= MaxQuestionnaireFiles {
		return 0, ErrQuestionnaireFull
	}
	// The same picture sent again after a dropped connection is kept once.
	err = tx.QueryRow(ctx, `SELECT id FROM owner_questionnaire_files WHERE questionnaire_id = $1 AND question = $2 AND octet_length(data) = octet_length($3::bytea) AND data = $3`, q, f.Question, f.Data).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		err = tx.QueryRow(ctx, `INSERT INTO owner_questionnaire_files (questionnaire_id, workspace_id, question, content_type, data) VALUES ($1, $2, $3, $4, $5) RETURNING id`,
			q, ws, f.Question, f.ContentType, f.Data).Scan(&id)
	}
	if err != nil {
		return 0, fmt.Errorf("save questionnaire file: %w", err)
	}
	return id, tx.Commit(ctx)
}

// RemoveFile takes a file back. Removing it twice is fine.
func (r *QuestionnaireRepository) RemoveFile(ctx context.Context, hash []byte, now time.Time, id int) error {
	if _, err := r.ByLink(ctx, hash, now); err != nil {
		return err
	}
	_, err := r.pool.Exec(ctx, `DELETE FROM owner_questionnaire_files f USING owner_questionnaires q WHERE f.questionnaire_id = q.id AND f.id = $3 AND `+linkOpen, hash, now, id)
	return err
}

// Files lists a questionnaire's files without their contents.
func (r *QuestionnaireRepository) Files(ctx context.Context, questionnaire int) ([]QuestionnaireFile, error) {
	rows, err := r.pool.Query(ctx, `SELECT id, question, content_type FROM owner_questionnaire_files WHERE questionnaire_id = $1 ORDER BY id`, questionnaire)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (f QuestionnaireFile, err error) {
		err = row.Scan(&f.ID, &f.Question, &f.ContentType)
		return f, err
	})
}

// File reads one file of a questionnaire.
func (r *QuestionnaireRepository) File(ctx context.Context, questionnaire, id int) (f QuestionnaireFile, err error) {
	err = r.pool.QueryRow(ctx, `SELECT id, question, content_type, data FROM owner_questionnaire_files WHERE questionnaire_id = $1 AND id = $2`, questionnaire, id).Scan(&f.ID, &f.Question, &f.ContentType, &f.Data)
	if errors.Is(err, pgx.ErrNoRows) {
		return f, ErrNotFound
	}
	return f, err
}

// StoreDetails are the settings a questionnaire can change, as the store has
// them now, under the question's key.
type StoreDetails struct {
	Values map[string]string
	Hours  []domain.PickupInterval
	Exists bool // the business has an online store
}

type questionnaireDB interface {
	QueryRow(context.Context, string, ...any) pgx.Row
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

// StoreDetails reads what the business has now.
func (r *QuestionnaireRepository) StoreDetails(ctx context.Context, ws int) (StoreDetails, error) {
	return readStoreDetails(ctx, r.pool, ws, "")
}

func readStoreDetails(ctx context.Context, q questionnaireDB, ws int, lock string) (d StoreDetails, err error) {
	d.Values = map[string]string{}
	var name, address, phone, arrival string
	var prep int
	err = q.QueryRow(ctx, `SELECT display_name, pickup_address, public_phone, arrival_instructions, pickup_prep_minutes FROM storefronts WHERE workspace_id = $1 `+lock, ws).Scan(&name, &address, &phone, &arrival, &prep)
	if errors.Is(err, pgx.ErrNoRows) {
		err = q.QueryRow(ctx, `SELECT name FROM workspaces WHERE id = $1`, ws).Scan(&name)
		d.Values["name"] = name
		return d, err
	}
	if err != nil {
		return d, fmt.Errorf("store details: %w", err)
	}
	d.Exists = true
	d.Values["name"], d.Values["address"], d.Values["phone"], d.Values["arrival"] = name, address, phone, arrival
	if prep > 0 {
		d.Values["prep"] = strconv.Itoa(prep)
	}
	rows, err := q.Query(ctx, `SELECT weekday, opens_minute, closes_minute FROM storefront_pickup_hours WHERE workspace_id = $1 ORDER BY weekday, opens_minute`, ws)
	if err != nil {
		return d, err
	}
	d.Hours, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (h domain.PickupInterval, err error) {
		var day int
		err = row.Scan(&day, &h.Opens, &h.Closes)
		h.Weekday = time.Weekday(day)
		return h, err
	})
	return d, err
}

// QuestionnaireChange is what the owner approved, and what the page showed as
// the store's own at that moment.
type QuestionnaireChange struct {
	ID, Revision int
	Was          StoreDetails
	Set          map[string]string       // only what changes
	Hours        []domain.PickupInterval // nil: unchanged
}

// Apply changes the live store to the approved answers, all or nothing, once.
func (r *QuestionnaireRepository) Apply(ctx context.Context, ws int, owner string, c QuestionnaireChange, now time.Time) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	live, err := readStoreDetails(ctx, tx, ws, "FOR UPDATE")
	if err != nil {
		return err
	}
	if !live.Exists {
		return ErrNoStore
	}
	var revision int
	var applied bool
	err = tx.QueryRow(ctx, `SELECT revision, applied_at IS NOT NULL FROM owner_questionnaires WHERE id = $1 AND workspace_id = $2 AND submitted_at IS NOT NULL FOR UPDATE`, c.ID, ws).Scan(&revision, &applied)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return ErrNotFound
	case err != nil:
		return err
	case applied: // a second tap
		return nil
	case revision != c.Revision || !maps.Equal(live.Values, c.Was.Values) || !sameHours(live.Hours, c.Was.Hours):
		return ErrQuestionnaireChanged
	}
	next := maps.Clone(live.Values)
	changed := make([]string, 0, len(c.Set)+1)
	for k, v := range c.Set {
		next[k] = v
		changed = append(changed, k)
	}
	prep, _ := strconv.Atoi(next["prep"])
	if _, err := tx.Exec(ctx, `
		UPDATE storefronts SET display_name = $2, pickup_address = $3, public_phone = $4, arrival_instructions = $5, pickup_prep_minutes = $6,
		       legacy_pickup = legacy_pickup AND $3 = '', updated_at = NOW() WHERE workspace_id = $1`,
		ws, next["name"], next["address"], next["phone"], next["arrival"], prep); err != nil {
		return fmt.Errorf("apply answers: %w", err)
	}
	if c.Hours != nil {
		changed = append(changed, "hours")
		if _, err := tx.Exec(ctx, `DELETE FROM storefront_pickup_hours WHERE workspace_id = $1`, ws); err != nil {
			return err
		}
		for _, h := range c.Hours {
			if _, err := tx.Exec(ctx, `INSERT INTO storefront_pickup_hours (workspace_id, weekday, opens_minute, closes_minute) VALUES ($1, $2, $3, $4)`, ws, int(h.Weekday), h.Opens, h.Closes); err != nil {
				return err
			}
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE owner_questionnaires SET applied_at = $2 WHERE id = $1`, c.ID, now); err != nil {
		return err
	}
	if err := audit(ctx, tx, ws, owner, "questionnaire_applied", map[string]any{"changed": changed}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func sameHours(a, b []domain.PickupInterval) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// ClaimNotice takes one submitted questionnaire whose notice hasn't gone out,
// so that only one machine sends it. An unsent one is taken again later.
func (r *QuestionnaireRepository) ClaimNotice(ctx context.Context, now time.Time) (q Questionnaire, ok bool, err error) {
	var id int
	err = r.pool.QueryRow(ctx, `
		UPDATE owner_questionnaires SET notice_tried_at = $1 WHERE id = (
		  SELECT id FROM owner_questionnaires WHERE submitted_at IS NOT NULL AND notified_at IS NULL AND (notice_tried_at IS NULL OR notice_tried_at < $2)
		  ORDER BY submitted_at LIMIT 1 FOR UPDATE SKIP LOCKED) RETURNING id`, now, now.Add(-10*time.Minute)).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return q, false, nil
	}
	if err != nil {
		return q, false, err
	}
	q, err = r.Get(ctx, id)
	return q, err == nil, err
}

// NoticeSent records that the founder was told.
func (r *QuestionnaireRepository) NoticeSent(ctx context.Context, id int, now time.Time) error {
	_, err := r.pool.Exec(ctx, `UPDATE owner_questionnaires SET notified_at = $2 WHERE id = $1`, id, now)
	return err
}

// Businesses lists every business, newest first, to choose one from.
func (r *QuestionnaireRepository) Businesses(ctx context.Context) ([]Questionnaire, error) {
	rows, err := r.pool.Query(ctx, `SELECT w.id, COALESCE(NULLIF(s.display_name, ''), w.name) FROM workspaces w LEFT JOIN storefronts s ON s.workspace_id = w.id ORDER BY w.id DESC LIMIT 500`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (q Questionnaire, err error) {
		err = row.Scan(&q.WorkspaceID, &q.Business)
		return q, err
	})
}
