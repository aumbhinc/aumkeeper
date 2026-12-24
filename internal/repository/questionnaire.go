package repository

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Owner questionnaires (#1570). Three doors, each with its own check:
// staff (a questionnaire's ID, for platform admins), the owner's link (its
// key), and the signed-in owner (their workspace).

var (
	// ErrQuestionnaireGone covers unknown, stopped and expired links alike.
	ErrQuestionnaireGone = errors.New("questionnaire link is not valid")
	// ErrQuestionnaireSent means the answers are sent, so they can't change.
	ErrQuestionnaireSent = errors.New("questionnaire already sent")
	// ErrQuestionnaireExists means the business already has one.
	ErrQuestionnaireExists = errors.New("business already has a questionnaire")
	// ErrQuestionnaireChanged means an answer is not the one the owner saw.
	ErrQuestionnaireChanged = errors.New("answer changed since it was shown")
	// ErrStoreChanged means the store is not as the owner saw it.
	ErrStoreChanged = errors.New("store changed since it was shown")
	// ErrQuestionnaireFull means no more files fit.
	ErrQuestionnaireFull = errors.New("too many files")
)

// QuestionnaireDays is how long a link works.
const QuestionnaireDays = 60

// MaxQuestionnaireFiles is the most files one questionnaire holds.
const MaxQuestionnaireFiles = 24

type QuestionnaireAnswer struct {
	Question                              string
	Known, KnownFrom, Note, State, Answer string
	AnsweredAt, AppliedAt                 *time.Time
}

// Value is the answer to use: "" unless it was confirmed or given.
func (a QuestionnaireAnswer) Value() string {
	switch a.State {
	case domain.AnswerConfirmed, domain.AnswerCorrected, domain.AnswerGiven:
		return a.Answer
	}
	return ""
}

type QuestionnaireFile struct {
	ID          int64
	Kind        string
	ContentType string
	Size        int
	CreatedAt   time.Time
}

type Questionnaire struct {
	ID, WorkspaceID                 int64
	Business, Template              string
	Title                           string // what customers call the business, for its own link
	CreatedAt, ExpiresAt            time.Time
	RevokedAt, StartedAt, Submitted *time.Time
	SubmittedName, ConsentText      string
	Answers                         map[string]QuestionnaireAnswer
	Files                           []QuestionnaireFile
}

// Usable reports whether the link still works.
func (q Questionnaire) Usable(now time.Time) bool {
	return q.RevokedAt == nil && q.ExpiresAt.After(now)
}

// FilesOf lists the files of one kind.
func (q Questionnaire) FilesOf(kind string) []QuestionnaireFile {
	var out []QuestionnaireFile
	for _, f := range q.Files {
		if f.Kind == kind {
			out = append(out, f)
		}
	}
	return out
}

func newQuestionnaireKey() (key string, hash []byte, err error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", nil, err
	}
	key = base64.RawURLEncoding.EncodeToString(b)
	return key, questionnaireHash(key), nil
}

func questionnaireHash(key string) []byte { h := sha256.Sum256([]byte(key)); return h[:] }

// CreateQuestionnaire starts a business's questionnaire and returns its key,
// which is never stored. What the business already shows the public on a live
// store is filled in; a store that isn't live fills in nothing, because staff
// see this page and may not see private details without the owner's grant.
func CreateQuestionnaire(ctx context.Context, pool *pgxpool.Pool, admin string, ws int, template string, now time.Time) (id int64, key string, err error) {
	t, ok := domain.QuestionnaireByKey(template)
	if !ok {
		return 0, "", ErrProspectInvalid
	}
	key, hash, err := newQuestionnaireKey()
	if err != nil {
		return 0, "", err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, "", err
	}
	defer tx.Rollback(ctx)
	var owned bool
	err = tx.QueryRow(ctx, `SELECT NOT w.unclaimed AND EXISTS (SELECT 1 FROM workspace_members m WHERE m.workspace_id=w.id AND m.role='owner')
		FROM workspaces w WHERE w.id=$1 FOR UPDATE`, ws).Scan(&owned)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !owned {
		return 0, "", ErrNotFound
	}
	if err != nil {
		return 0, "", err
	}
	err = tx.QueryRow(ctx, `INSERT INTO owner_questionnaires (workspace_id, template, token_hash, created_by_admin_email, expires_at)
		VALUES ($1,$2,$3,$4,$5) ON CONFLICT (workspace_id) DO NOTHING RETURNING id`,
		ws, t.Key, hash, strings.ToLower(strings.TrimSpace(admin)), now.AddDate(0, 0, QuestionnaireDays)).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, "", ErrQuestionnaireExists
	}
	if err != nil {
		return 0, "", err
	}
	known, err := publicStoreFacts(ctx, tx, ws)
	if err != nil {
		return 0, "", err
	}
	for _, q := range t.Questions {
		value, from := known[q.Key], "store"
		if value != "" {
			if value, err = domain.NormalizeAnswer(q, value); err != nil {
				value = ""
			}
		}
		if value == "" {
			value, from = q.Suggest, "staff"
		}
		if value == "" {
			from = ""
		}
		if _, err := tx.Exec(ctx, `INSERT INTO owner_questionnaire_answers (questionnaire_id, question, known, known_from) VALUES ($1,$2,$3,$4)`, id, q.Key, value, from); err != nil {
			return 0, "", err
		}
	}
	if err := audit(ctx, tx, ws, admin, "questionnaire_create", map[string]any{"questionnaire_id": id}); err != nil {
		return 0, "", err
	}
	return id, key, tx.Commit(ctx)
}

// publicStoreFacts is what a live store shows everyone, by question.
func publicStoreFacts(ctx context.Context, tx pgx.Tx, ws int) (map[string]string, error) {
	out := map[string]string{}
	var name, address, phone string
	var prep int
	err := tx.QueryRow(ctx, `SELECT display_name, pickup_address, public_phone, pickup_prep_minutes FROM storefronts WHERE workspace_id=$1 AND enabled`, ws).Scan(&name, &address, &phone, &prep)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	out["name"], out["address"], out["phone"] = name, address, phone
	if prep > 0 {
		out["prep"] = strconv.Itoa(prep)
	}
	hours, err := storeHours(ctx, tx, ws)
	out["hours"] = domain.EncodeHours(hours)
	return out, err
}

func storeHours(ctx context.Context, db CommerceDB, ws int) ([]domain.PickupInterval, error) {
	rows, err := db.Query(ctx, `SELECT weekday, opens_minute, closes_minute FROM storefront_pickup_hours WHERE workspace_id=$1 ORDER BY weekday, opens_minute`, ws)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (domain.PickupInterval, error) {
		var h domain.PickupInterval
		var d int
		err := r.Scan(&d, &h.Opens, &h.Closes)
		h.Weekday = time.Weekday(d)
		return h, err
	})
}

const questionnaireColumns = `q.id, q.workspace_id, w.name, q.template, q.created_at, q.expires_at, q.revoked_at, q.started_at, q.submitted_at, q.submitted_name, q.consent_text,
	COALESCE((SELECT NULLIF(s.display_name, '') FROM storefronts s WHERE s.workspace_id=w.id AND s.enabled), w.name)`

func scanQuestionnaire(row pgx.Row) (Questionnaire, error) {
	var q Questionnaire
	err := row.Scan(&q.ID, &q.WorkspaceID, &q.Business, &q.Template, &q.CreatedAt, &q.ExpiresAt, &q.RevokedAt, &q.StartedAt, &q.Submitted, &q.SubmittedName, &q.ConsentText, &q.Title)
	return q, err
}

func fillQuestionnaire(ctx context.Context, db CommerceDB, q *Questionnaire) error {
	rows, err := db.Query(ctx, `SELECT question, known, known_from, note, state, answer, answered_at, applied_at FROM owner_questionnaire_answers WHERE questionnaire_id=$1`, q.ID)
	if err != nil {
		return err
	}
	answers, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (QuestionnaireAnswer, error) {
		var a QuestionnaireAnswer
		return a, r.Scan(&a.Question, &a.Known, &a.KnownFrom, &a.Note, &a.State, &a.Answer, &a.AnsweredAt, &a.AppliedAt)
	})
	if err != nil {
		return err
	}
	q.Answers = map[string]QuestionnaireAnswer{}
	for _, a := range answers {
		q.Answers[a.Question] = a
	}
	rows, err = db.Query(ctx, `SELECT id, kind, content_type, octet_length(data), created_at FROM owner_questionnaire_files WHERE questionnaire_id=$1 ORDER BY id`, q.ID)
	if err != nil {
		return err
	}
	q.Files, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (QuestionnaireFile, error) {
		var f QuestionnaireFile
		return f, r.Scan(&f.ID, &f.Kind, &f.ContentType, &f.Size, &f.CreatedAt)
	})
	return err
}

func loadQuestionnaire(ctx context.Context, db CommerceDB, where string, args ...any) (Questionnaire, error) {
	q, err := scanQuestionnaire(db.QueryRow(ctx, `SELECT `+questionnaireColumns+` FROM owner_questionnaires q JOIN workspaces w ON w.id=q.workspace_id WHERE `+where, args...))
	if errors.Is(err, pgx.ErrNoRows) {
		return q, ErrNotFound
	}
	if err != nil {
		return q, err
	}
	return q, fillQuestionnaire(ctx, db, &q)
}

// QuestionnaireByID is for platform staff.
func QuestionnaireByID(ctx context.Context, pool *pgxpool.Pool, id int64) (Questionnaire, error) {
	return loadQuestionnaire(ctx, pool, `q.id=$1`, id)
}

// QuestionnaireForWorkspace is for the signed-in owner of ws.
func QuestionnaireForWorkspace(ctx context.Context, pool *pgxpool.Pool, ws int) (Questionnaire, error) {
	return loadQuestionnaire(ctx, pool, `q.workspace_id=$1`, ws)
}

// QuestionnaireByKey is for the holder of the link.
func QuestionnaireByKey(ctx context.Context, pool *pgxpool.Pool, key string, now time.Time) (Questionnaire, error) {
	q, err := loadQuestionnaire(ctx, pool, `q.token_hash=$1 AND q.revoked_at IS NULL AND q.expires_at>$2`, questionnaireHash(key), now)
	if errors.Is(err, ErrNotFound) {
		return q, ErrQuestionnaireGone
	}
	return q, err
}

// ListQuestionnaires is the staff list, those waiting on staff first.
func ListQuestionnaires(ctx context.Context, pool *pgxpool.Pool) ([]Questionnaire, error) {
	rows, err := pool.Query(ctx, `SELECT `+questionnaireColumns+` FROM owner_questionnaires q JOIN workspaces w ON w.id=q.workspace_id
		ORDER BY (q.submitted_at IS NULL), COALESCE(q.submitted_at, q.created_at) DESC LIMIT 100`)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Questionnaire, error) { return scanQuestionnaire(r) })
	if err != nil {
		return nil, err
	}
	for i := range list {
		if err := fillQuestionnaire(ctx, pool, &list[i]); err != nil {
			return nil, err
		}
	}
	return list, nil
}

// QuestionnaireBusinesses lists businesses with an owner and no
// questionnaire yet whose name contains search, for the staff form.
func QuestionnaireBusinesses(ctx context.Context, pool *pgxpool.Pool, search string) (map[int]string, error) {
	rows, err := pool.Query(ctx, `SELECT w.id, w.name FROM workspaces w WHERE NOT w.unclaimed AND strpos(lower(w.name), lower($1)) > 0
		AND EXISTS (SELECT 1 FROM workspace_members m WHERE m.workspace_id=w.id AND m.role='owner')
		AND NOT EXISTS (SELECT 1 FROM owner_questionnaires q WHERE q.workspace_id=w.id) ORDER BY w.id DESC LIMIT 20`, search)
	if err != nil {
		return nil, err
	}
	out := map[int]string{}
	var id int
	var name string
	_, err = pgx.ForEachRow(rows, []any{&id, &name}, func() error { out[id] = name; return nil })
	return out, err
}

// staffQuestionnaire runs change with the questionnaire locked and records
// what staff did.
func staffQuestionnaire(ctx context.Context, pool *pgxpool.Pool, admin string, id int64, action string, change func(tx pgx.Tx, sent bool) error) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var ws int
	var sent bool
	if err := tx.QueryRow(ctx, `SELECT workspace_id, submitted_at IS NOT NULL FROM owner_questionnaires WHERE id=$1 FOR UPDATE`, id).Scan(&ws, &sent); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	if err := change(tx, sent); err != nil {
		return err
	}
	if err := audit(ctx, tx, ws, admin, action, map[string]any{"questionnaire_id": id}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// RenewQuestionnaire makes a new link; the old one stops working at once.
// Answers are kept.
func RenewQuestionnaire(ctx context.Context, pool *pgxpool.Pool, admin string, id int64, now time.Time) (string, error) {
	key, hash, err := newQuestionnaireKey()
	if err != nil {
		return "", err
	}
	return key, staffQuestionnaire(ctx, pool, admin, id, "questionnaire_new_link", func(tx pgx.Tx, _ bool) error {
		_, err := tx.Exec(ctx, `UPDATE owner_questionnaires SET token_hash=$2, expires_at=$3, revoked_at=NULL WHERE id=$1`, id, hash, now.AddDate(0, 0, QuestionnaireDays))
		return err
	})
}

// StopQuestionnaire ends the link at once. Answers are kept.
func StopQuestionnaire(ctx context.Context, pool *pgxpool.Pool, admin string, id int64, now time.Time) error {
	return staffQuestionnaire(ctx, pool, admin, id, "questionnaire_stop", func(tx pgx.Tx, _ bool) error {
		_, err := tx.Exec(ctx, `UPDATE owner_questionnaires SET revoked_at=COALESCE(revoked_at,$2) WHERE id=$1`, id, now)
		return err
	})
}

// PrepareQuestion sets what AumKeeper offers for a question nobody has
// answered yet. Staff can never write an answer.
func PrepareQuestion(ctx context.Context, pool *pgxpool.Pool, admin string, id int64, question, known, note string) error {
	return staffQuestionnaire(ctx, pool, admin, id, "questionnaire_prepare", func(tx pgx.Tx, sent bool) error {
		if sent {
			return ErrQuestionnaireSent
		}
		tag, err := tx.Exec(ctx, `UPDATE owner_questionnaire_answers SET known_from=CASE WHEN known=$3 THEN known_from WHEN $3='' THEN '' ELSE 'staff' END, known=$3, note=$4
			WHERE questionnaire_id=$1 AND question=$2 AND state='open'`, id, question, known, note)
		if err == nil && tag.RowsAffected() == 0 {
			return ErrQuestionnaireChanged
		}
		return err
	})
}

// lockByKey locks the link's questionnaire. seen is the questionnaire the
// page was made for: a page left open from another link must not write here.
func lockByKey(ctx context.Context, tx pgx.Tx, key string, seen int64, now time.Time) (ws int, sent bool, err error) {
	err = tx.QueryRow(ctx, `SELECT workspace_id, submitted_at IS NOT NULL FROM owner_questionnaires
		WHERE token_hash=$1 AND id=$2 AND revoked_at IS NULL AND expires_at>$3 FOR UPDATE`, questionnaireHash(key), seen, now).Scan(&ws, &sent)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, ErrQuestionnaireGone
	}
	return ws, sent, err
}

func byKey(ctx context.Context, pool *pgxpool.Pool, key string, seen int64, now time.Time, change func(tx pgx.Tx, ws int) error) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	ws, sent, err := lockByKey(ctx, tx, key, seen, now)
	if err != nil {
		return err
	}
	if sent {
		return ErrQuestionnaireSent
	}
	if err := change(tx, ws); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE owner_questionnaires SET started_at=COALESCE(started_at,$2) WHERE id=$1`, seen, now); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// AnswerQuestion saves one answer. value is normalized; "" with unsure means
// the owner doesn't know. The state follows from what AumKeeper had.
func AnswerQuestion(ctx context.Context, pool *pgxpool.Pool, key string, seen int64, question, value string, now time.Time) error {
	return byKey(ctx, pool, key, seen, now, func(tx pgx.Tx, _ int) error { return setAnswer(ctx, tx, seen, question, value, now) })
}

func setAnswer(ctx context.Context, tx pgx.Tx, id int64, question, value string, now time.Time) error {
	tag, err := tx.Exec(ctx, `UPDATE owner_questionnaire_answers SET answer=$3, answered_at=$4, applied_at=NULL, applied_by_user_id=NULL,
		state=CASE WHEN $3='' THEN 'unsure' WHEN known='' THEN 'answered' WHEN known=$3 THEN 'confirmed' ELSE 'corrected' END
		WHERE questionnaire_id=$1 AND question=$2`, id, question, value, now)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

// ConfirmQuestion says that shown, which the owner saw, is right. If staff
// changed it meanwhile nothing is saved.
func ConfirmQuestion(ctx context.Context, pool *pgxpool.Pool, key string, seen int64, question, shown string, now time.Time) error {
	return byKey(ctx, pool, key, seen, now, func(tx pgx.Tx, _ int) error {
		tag, err := tx.Exec(ctx, `UPDATE owner_questionnaire_answers SET answer=known, state='confirmed', answered_at=$4, applied_at=NULL, applied_by_user_id=NULL
			WHERE questionnaire_id=$1 AND question=$2 AND known=$3 AND known<>''`, seen, question, shown, now)
		if err == nil && tag.RowsAffected() == 0 {
			return ErrQuestionnaireChanged
		}
		return err
	})
}

// AddQuestionnaireFile stores a checked file privately and marks its question
// answered. The same file sent twice is kept once.
func AddQuestionnaireFile(ctx context.Context, pool *pgxpool.Pool, key string, seen int64, question, kind, contentType string, data []byte, now time.Time) error {
	return byKey(ctx, pool, key, seen, now, func(tx pgx.Tx, ws int) error {
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM owner_questionnaire_files WHERE questionnaire_id=$1`, seen).Scan(&n); err != nil {
			return err
		}
		if n >= MaxQuestionnaireFiles {
			return ErrQuestionnaireFull
		}
		sum := sha256.Sum256(data)
		if _, err := tx.Exec(ctx, `INSERT INTO owner_questionnaire_files (questionnaire_id, workspace_id, kind, content_type, data, digest)
			VALUES ($1,$2,$3,$4,$5,$6) ON CONFLICT (questionnaire_id, kind, digest) DO NOTHING`, seen, ws, kind, contentType, data, sum[:]); err != nil {
			return err
		}
		return setAnswer(ctx, tx, seen, question, "files", now)
	})
}

// RemoveQuestionnaireFile deletes one of the link's own files. With none of
// kinds left, the question is open again.
func RemoveQuestionnaireFile(ctx context.Context, pool *pgxpool.Pool, key string, seen, file int64, question string, kinds []string, now time.Time) error {
	return byKey(ctx, pool, key, seen, now, func(tx pgx.Tx, _ int) error {
		if _, err := tx.Exec(ctx, `DELETE FROM owner_questionnaire_files WHERE id=$1 AND questionnaire_id=$2 AND kind=ANY($3)`, file, seen, kinds); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE owner_questionnaire_answers SET state='open', answer='', answered_at=NULL WHERE questionnaire_id=$1 AND question=$2
			AND NOT EXISTS (SELECT 1 FROM owner_questionnaire_files WHERE questionnaire_id=$1 AND kind=ANY($3))`, seen, question, kinds)
		return err
	})
}

// questionnaireNoticeGap keeps sending and reopening from filling the team's
// inbox: a second email waits this long after the first.
const questionnaireNoticeGap = time.Hour

// SubmitQuestionnaire records who sent the answers and what they agreed to,
// and that the team is to be told.
func SubmitQuestionnaire(ctx context.Context, pool *pgxpool.Pool, key string, seen int64, name, consent string, now time.Time) error {
	return byKey(ctx, pool, key, seen, now, func(tx pgx.Tx, _ int) error {
		_, err := tx.Exec(ctx, `UPDATE owner_questionnaires SET submitted_at=$2, submitted_name=$3, consent_text=$4,
			notice_due_at=GREATEST($2::timestamptz, notice_sent_at + $5::interval) WHERE id=$1`, seen, now, name, consent, questionnaireNoticeGap)
		return err
	})
}

// QuestionnaireNotice is one email the team is owed.
type QuestionnaireNotice struct {
	Questionnaire
	lease time.Time
}

// ClaimQuestionnaireNotices takes the emails that are due. Each comes back in
// five minutes unless SentQuestionnaireNotice says it went out, so a failed
// send or a restart loses nothing and two machines don't send the same one.
func ClaimQuestionnaireNotices(ctx context.Context, pool *pgxpool.Pool, now time.Time) ([]QuestionnaireNotice, error) {
	rows, err := pool.Query(ctx, `UPDATE owner_questionnaires SET notice_due_at=$2 WHERE id IN (
		SELECT id FROM owner_questionnaires WHERE notice_due_at<=$1 ORDER BY notice_due_at LIMIT 20 FOR UPDATE SKIP LOCKED)
		RETURNING id, notice_due_at`, now, now.Add(5*time.Minute))
	if err != nil {
		return nil, err
	}
	due, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (QuestionnaireNotice, error) {
		var n QuestionnaireNotice
		return n, r.Scan(&n.ID, &n.lease)
	})
	if err != nil {
		return nil, err
	}
	for i := range due {
		if due[i].Questionnaire, err = QuestionnaireByID(ctx, pool, due[i].ID); err != nil {
			return nil, err
		}
	}
	return due, nil
}

// SentQuestionnaireNotice records that n went out. If the answers were sent
// again meanwhile, that later email stays due.
func SentQuestionnaireNotice(ctx context.Context, pool *pgxpool.Pool, n QuestionnaireNotice, now time.Time) error {
	_, err := pool.Exec(ctx, `UPDATE owner_questionnaires SET notice_sent_at=$3,
		notice_due_at=CASE WHEN notice_due_at=$2 THEN NULL ELSE notice_due_at END WHERE id=$1`, n.ID, n.lease, now)
	return err
}

// ReopenQuestionnaire lets the link's holder change sent answers. Once any
// answer is on the store, the store's own pages are where to change it.
func ReopenQuestionnaire(ctx context.Context, pool *pgxpool.Pool, key string, seen int64, now time.Time) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, _, err := lockByKey(ctx, tx, key, seen, now); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE owner_questionnaires SET submitted_at=NULL, notice_due_at=NULL WHERE id=$1
		AND NOT EXISTS (SELECT 1 FROM owner_questionnaire_answers WHERE questionnaire_id=$1 AND applied_at IS NOT NULL)`, seen)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrQuestionnaireSent
	}
	return tx.Commit(ctx)
}

// QuestionnaireFileData reads one file. ws is the signed-in owner's
// workspace, or 0 for platform staff, who name the questionnaire instead.
func QuestionnaireFileData(ctx context.Context, pool *pgxpool.Pool, ws int, questionnaire, file int64) (data []byte, contentType string, err error) {
	err = pool.QueryRow(ctx, `SELECT data, content_type FROM owner_questionnaire_files WHERE id=$1 AND (($2 > 0 AND workspace_id=$2) OR ($2 = 0 AND questionnaire_id=$3))`, file, ws, questionnaire).Scan(&data, &contentType)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, "", ErrNotFound
	}
	return data, contentType, err
}

// StoreFacts is what the store has now for each question that can be put on
// it, in the form answers are stored; "logo" is the logo's fingerprint. A
// business without a store gets pgx.ErrNoRows.
func StoreFacts(ctx context.Context, db CommerceDB, ws int) (map[string]string, error) {
	var name, address, phone, logo string
	var prep int
	if err := db.QueryRow(ctx, `SELECT s.display_name, s.pickup_address, s.public_phone, s.pickup_prep_minutes,
		COALESCE((SELECT md5(i.image_data) FROM storefront_brand_images i WHERE i.workspace_id=s.workspace_id AND i.kind='logo'), '')
		FROM storefronts s WHERE s.workspace_id=$1`, ws).Scan(&name, &address, &phone, &prep, &logo); err != nil {
		return nil, err
	}
	hours, err := storeHours(ctx, db, ws)
	if err != nil {
		return nil, err
	}
	out := map[string]string{"name": name, "address": strings.ReplaceAll(address, "\r\n", "\n"), "phone": phone, "hours": domain.EncodeHours(hours), "logo": logo}
	if prep > 0 {
		out["prep"] = strconv.Itoa(prep)
	}
	return out, nil
}

// QuestionnaireMenu reads the menu files ids that the signed-in owner of ws
// chose, in the order they were sent. One that isn't theirs is ErrNotFound.
func QuestionnaireMenu(ctx context.Context, pool *pgxpool.Pool, ws int, ids []int64) ([][]byte, error) {
	rows, err := pool.Query(ctx, `SELECT data FROM owner_questionnaire_files WHERE workspace_id=$1 AND kind='menu' AND id=ANY($2) ORDER BY id`, ws, ids)
	if err != nil {
		return nil, err
	}
	files, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err == nil && len(files) != len(ids) {
		return nil, ErrNotFound
	}
	return files, err
}

// ApplyQuestionnaire puts the answers the signed-in owner ticked on their
// store, all or none. shown holds each answer as they saw it and live what
// the page said the store had (StoreFacts): if either has changed since,
// nothing is saved. logo is the file they chose, or 0.
func ApplyQuestionnaire(ctx context.Context, pool *pgxpool.Pool, userID, ws int, shown, live map[string]string, logo int64, now time.Time) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	// The store first, then the questionnaire, as every saver here does.
	if err := lockStorefrontRow(ctx, tx, ws); err != nil {
		return err
	}
	var id int64
	var template string
	if err := tx.QueryRow(ctx, `SELECT id, template FROM owner_questionnaires WHERE workspace_id=$1 AND submitted_at IS NOT NULL FOR UPDATE`, ws).Scan(&id, &template); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	t, _ := domain.QuestionnaireByKey(template)
	q := Questionnaire{ID: id}
	if err := fillQuestionnaire(ctx, tx, &q); err != nil {
		return err
	}
	current, err := StoreFacts(ctx, tx, ws)
	if err != nil {
		return err
	}
	// column is one of the three names below, never input.
	set := func(column, value string) error {
		_, err := tx.Exec(ctx, `UPDATE storefronts SET `+column+`=$2, updated_at=now() WHERE workspace_id=$1`, ws, value)
		return err
	}
	for key, want := range shown {
		question, ok := t.Question(key)
		if !ok || !question.Applies {
			return ErrProspectInvalid
		}
		value := q.Answers[key].Value()
		if value == "" || value != want {
			return ErrQuestionnaireChanged
		}
		if current[key] != live[key] {
			return ErrStoreChanged
		}
		switch key {
		case "name":
			err = set("display_name", value)
		case "address":
			err = set("pickup_address", value)
		case "phone":
			err = set("public_phone", value)
		case "prep":
			_, err = tx.Exec(ctx, `UPDATE storefronts SET pickup_prep_minutes=$2::int WHERE workspace_id=$1`, ws, value)
		case "hours":
			err = replaceStoreHours(ctx, tx, ws, value)
		case "logo":
			err = useQuestionnaireLogo(ctx, tx, ws, id, logo)
		default:
			err = ErrProspectInvalid
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE owner_questionnaire_answers SET applied_at=$3, applied_by_user_id=$4 WHERE questionnaire_id=$1 AND question=$2`, id, key, now, userID); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func replaceStoreHours(ctx context.Context, tx pgx.Tx, ws int, value string) error {
	hours, err := domain.DecodeHours(value)
	if err != nil || len(hours) == 0 {
		return ErrPickupSchedule
	}
	var prep, cutoff int
	if err := tx.QueryRow(ctx, `SELECT pickup_prep_minutes, pickup_cutoff_minutes FROM storefronts WHERE workspace_id=$1`, ws).Scan(&prep, &cutoff); err != nil {
		return err
	}
	return SavePickupSchedule(ctx, tx, ws, hours, prep, cutoff) // a savepoint of this transaction
}

func useQuestionnaireLogo(ctx context.Context, tx pgx.Tx, ws int, id, file int64) error {
	img := domain.ProductImage{}
	err := tx.QueryRow(ctx, `SELECT data, content_type FROM owner_questionnaire_files WHERE id=$1 AND questionnaire_id=$2 AND kind='logo' AND content_type LIKE 'image/%'`, file, id).Scan(&img.Data, &img.ContentType)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrQuestionnaireChanged
	}
	if err != nil {
		return err
	}
	return SaveStorefrontBrand(ctx, tx, ws, "logo", img)
}
