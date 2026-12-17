package conversation

// The conversation store against a real database (#903): storing, listing,
// reading and deleting; no other person or business can read, list, add
// to or delete a conversation; retention; and removal with the membership
// and the business. Skipped without TEST_DATABASE_URL; CI sets it.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5/pgxpool"
)

// convPool gives the test its own schema with every migration applied.
func convPool(t *testing.T, schema string) *pgxpool.Pool {
	t.Helper()
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	if _, err := admin.Exec(ctx, "DROP SCHEMA IF EXISTS "+schema+" CASCADE; CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	cfg, err := pgxpool.ParseConfig(dbURL)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Close()
		if c, err := pgxpool.New(context.Background(), dbURL); err == nil {
			c.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+schema+" CASCADE")
			c.Close()
		}
	})
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	return pool
}

// biz is one business with an owner and a member.
type biz struct {
	ws            int
	owner, member Person
}

type convFixture struct {
	pool  *pgxpool.Pool
	repos *repository.Repositories
	store *Store
	a, b  biz
	// both is one person who belongs to both businesses.
	bothA, bothB Person
	now          time.Time
}

func newConvFixture(t *testing.T, schema string) *convFixture {
	t.Helper()
	ctx := context.Background()
	pool := convPool(t, schema)
	repos := repository.New(pool)
	accounts := repository.NewAccountRepository(repos)
	f := &convFixture{pool: pool, repos: repos, store: NewStore(pool), now: time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)}
	join := func(ws int, email, role string) Person {
		u, err := accounts.UpsertUser(ctx, email)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, $3)`,
			ws, u.ID, role); err != nil {
			t.Fatal(err)
		}
		return Person{WorkspaceID: ws, UserID: u.ID}
	}
	mk := func(name string) biz {
		owner, err := accounts.UpsertUser(ctx, "owner@"+name+".example")
		if err != nil {
			t.Fatal(err)
		}
		ws, err := accounts.CreateWorkspace(ctx, owner.ID, "Owner", domain.Workspace{Name: name})
		if err != nil {
			t.Fatal(err)
		}
		return biz{ws: ws.ID, owner: Person{WorkspaceID: ws.ID, UserID: owner.ID},
			member: join(ws.ID, "member@"+name+".example", "member")}
	}
	f.a, f.b = mk("alpha"), mk("bravo")
	f.bothA = join(f.a.ws, "both@example.com", "member")
	f.bothB = join(f.b.ws, "both@example.com", "member")
	if f.bothA.UserID != f.bothB.UserID {
		t.Fatal("the shared person should be one user")
	}
	return f
}

func (f *convFixture) create(t *testing.T, p Person, title string, at time.Time) Conversation {
	t.Helper()
	c, err := f.store.Create(context.Background(), p, title, at)
	if err != nil {
		t.Fatalf("create %q: %v", title, err)
	}
	return c
}

func (f *convFixture) say(t *testing.T, p Person, id int64, role Role, body string, at time.Time) Message {
	t.Helper()
	m, err := f.store.Append(context.Background(), p, id, role, body, at)
	if err != nil {
		t.Fatalf("append %q: %v", body, err)
	}
	return m
}

// snapshot is every stored conversation and message, to show that a
// refused call changed nothing.
func (f *convFixture) snapshot(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	var b strings.Builder
	rows, err := f.pool.Query(ctx, `SELECT id, workspace_id, user_id, title, created_at, updated_at, last_activity_at
		FROM aum_conversations ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id, ws, user int64
		var title string
		var c, u, l time.Time
		if err := rows.Scan(&id, &ws, &user, &title, &c, &u, &l); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&b, "c %d %d %d %q %s %s %s\n", id, ws, user, title, c, u, l)
	}
	rows.Close()
	rows, err = f.pool.Query(ctx, `SELECT id, conversation_id, workspace_id, user_id, role, body, created_at
		FROM aum_conversation_messages ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id, conv, ws, user int64
		var role, body string
		var c time.Time
		if err := rows.Scan(&id, &conv, &ws, &user, &role, &body, &c); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&b, "m %d %d %d %d %s %q %s\n", id, conv, ws, user, role, body, c)
	}
	rows.Close()
	return b.String()
}

func (f *convFixture) count(t *testing.T, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := f.pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func titles(cs []Conversation) string {
	var s []string
	for _, c := range cs {
		s = append(s, c.Title)
	}
	return strings.Join(s, "|")
}

func TestConversationStoreListGetDelete(t *testing.T) {
	ctx := context.Background()
	f := newConvFixture(t, "aum_conv_basic")
	p := f.a.owner
	t0 := f.now

	stock := f.create(t, p, "  Low stock this week  ", t0)
	if stock.Title != "Low stock this week" || stock.WorkspaceID != p.WorkspaceID || stock.UserID != p.UserID || stock.Messages != 0 {
		t.Fatalf("created %+v", stock)
	}
	f.create(t, p, "Sales yesterday", t0.Add(time.Minute))
	q := f.say(t, p, stock.ID, RoleUser, "What is running low?", t0.Add(2*time.Minute))
	a := f.say(t, p, stock.ID, RoleAssistant, "Green tea: 3 left.", t0.Add(3*time.Minute))
	if q.ConversationID != stock.ID || a.Role != RoleAssistant || a.ID <= q.ID {
		t.Fatalf("messages %+v %+v", q, a)
	}

	// The conversation with the latest activity comes first.
	list, err := f.store.List(ctx, p, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := titles(list); got != "Low stock this week|Sales yesterday" {
		t.Fatalf("list %q", got)
	}
	if list[0].Messages != 2 || !list[0].LastActivityAt.Equal(t0.Add(3*time.Minute)) || !list[0].CreatedAt.Equal(t0) {
		t.Fatalf("listed %+v", list[0])
	}

	c, msgs, err := f.store.Get(ctx, p, stock.ID)
	if err != nil {
		t.Fatal(err)
	}
	if c.ID != stock.ID || c.Messages != 2 || len(msgs) != 2 ||
		msgs[0].Role != RoleUser || msgs[0].Body != "What is running low?" ||
		msgs[1].Role != RoleAssistant || msgs[1].Body != "Green tea: 3 left." {
		t.Fatalf("get %+v %+v", c, msgs)
	}
	// An out-of-order clock never moves the last activity back.
	f.say(t, p, stock.ID, RoleUser, "Thanks", t0)
	if c, _, _ := f.store.Get(ctx, p, stock.ID); !c.LastActivityAt.Equal(t0.Add(3 * time.Minute)) {
		t.Fatalf("last activity moved back to %s", c.LastActivityAt)
	}

	if err := f.store.Delete(ctx, p, stock.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.store.Get(ctx, p, stock.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get after delete: %v", err)
	}
	if err := f.store.Delete(ctx, p, stock.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete: %v", err)
	}
	if n := f.count(t, `SELECT count(*) FROM aum_conversation_messages WHERE conversation_id = $1`, stock.ID); n != 0 {
		t.Fatalf("%d messages outlived their conversation", n)
	}
	if _, err := f.store.Append(ctx, p, stock.ID, RoleUser, "hello?", t0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("append to a deleted conversation: %v", err)
	}

	// Deleting everything for the person leaves other people alone.
	f.create(t, p, "Another", t0)
	other := f.create(t, f.a.member, "Member's own", t0)
	n, err := f.store.DeleteAll(ctx, p)
	if err != nil || n != 2 {
		t.Fatalf("delete all: %d, %v", n, err)
	}
	if list, _ := f.store.List(ctx, p, 0); len(list) != 0 {
		t.Fatalf("left after delete all: %q", titles(list))
	}
	if _, _, err := f.store.Get(ctx, f.a.member, other.ID); err != nil {
		t.Fatalf("delete all removed another person's conversation: %v", err)
	}
}

func TestConversationValidationAndLimits(t *testing.T) {
	ctx := context.Background()
	f := newConvFixture(t, "aum_conv_limits")
	p := f.a.member
	c := f.create(t, p, strings.Repeat("é", MaxTitleChars+30), f.now)
	if got := []rune(c.Title); len(got) != MaxTitleChars {
		t.Fatalf("title kept %d characters", len(got))
	}

	for name, tc := range map[string]struct {
		role Role
		body string
	}{
		"unknown role": {"system", "hi"},
		"empty":        {RoleUser, "   \n"},
		"too long":     {RoleAssistant, strings.Repeat("a", MaxBodyChars+1)},
		"not utf-8":    {RoleUser, "\xff\xfe"},
		"nul":          {RoleUser, "a\x00b"},
	} {
		if _, err := f.store.Append(ctx, p, c.ID, tc.role, tc.body, f.now); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// The longest message fits, counted in characters, not bytes.
	f.say(t, p, c.ID, RoleAssistant, strings.Repeat("é", MaxBodyChars), f.now)

	// A person who is not a member of the business cannot start one there.
	for _, who := range []Person{{WorkspaceID: f.a.ws, UserID: f.b.owner.UserID}, {}, {WorkspaceID: f.a.ws}} {
		if _, err := f.store.Create(ctx, who, "x", f.now); !errors.Is(err, ErrDenied) {
			t.Errorf("create as %+v: %v", who, err)
		}
	}

	// A conversation keeps at most MaxMessages.
	for i := 1; i < MaxMessages; i++ {
		f.say(t, p, c.ID, RoleUser, fmt.Sprintf("m%d", i), f.now)
	}
	if _, err := f.store.Append(ctx, p, c.ID, RoleUser, "one more", f.now); !errors.Is(err, ErrFull) {
		t.Fatalf("append past the cap: %v", err)
	}
	if n := f.count(t, `SELECT count(*) FROM aum_conversation_messages WHERE conversation_id = $1`, c.ID); n != MaxMessages {
		t.Fatalf("%d messages stored", n)
	}

	// A person keeps at most MaxConversations per business, even when
	// creates race.
	for i := 1; i < MaxConversations-5; i++ {
		f.create(t, p, "", f.now)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 20)
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := f.store.Create(ctx, p, "race", f.now)
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	made := 0
	for err := range errs {
		switch {
		case err == nil:
			made++
		case !errors.Is(err, ErrFull):
			t.Fatalf("racing create: %v", err)
		}
	}
	if made != 5 {
		t.Fatalf("%d racing creates succeeded, want 5", made)
	}
	if n := f.count(t, `SELECT count(*) FROM aum_conversations WHERE workspace_id = $1 AND user_id = $2`,
		p.WorkspaceID, p.UserID); n != MaxConversations {
		t.Fatalf("%d conversations stored", n)
	}
	// The cap is per business: the same limit does not stop anyone else.
	f.create(t, f.a.owner, "owner still can", f.now)
}

// No call made as another person, in the same business or another one, or
// as the same person in another business, reads, lists, adds to or deletes
// a conversation, even with its id; and a refused call changes nothing.
func TestConversationIsolation(t *testing.T) {
	ctx := context.Background()
	f := newConvFixture(t, "aum_conv_isolation")
	mine := f.create(t, f.a.owner, "Alpha margins", f.now)
	f.say(t, f.a.owner, mine.ID, RoleUser, "What is our margin on tea?", f.now)
	f.say(t, f.a.owner, mine.ID, RoleAssistant, "42%.", f.now)
	shared := f.create(t, f.bothA, "Shared person's alpha question", f.now)
	f.say(t, f.bothA, shared.ID, RoleUser, "Alpha only", f.now)
	f.create(t, f.b.owner, "Bravo hours", f.now)
	before := f.snapshot(t)

	for name, tc := range map[string]struct {
		who    Person
		target Conversation
	}{
		"same business, other person":      {f.a.member, mine},
		"other business, its owner":        {f.b.owner, mine},
		"other business, forged workspace": {Person{WorkspaceID: f.a.ws, UserID: f.b.owner.UserID}, mine},
		"other person, forged as owner ws": {Person{WorkspaceID: f.b.ws, UserID: f.a.owner.UserID}, mine},
		"same person, other business":      {f.bothB, shared},
		"owner of the same business":       {f.a.owner, shared},
		"no person":                        {Person{}, mine},
	} {
		if _, _, err := f.store.Get(ctx, tc.who, tc.target.ID); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: get: %v", name, err)
		}
		list, err := f.store.List(ctx, tc.who, MaxListLimit)
		if err != nil {
			t.Fatalf("%s: list: %v", name, err)
		}
		for _, c := range list {
			if c.ID == tc.target.ID || c.WorkspaceID != tc.who.WorkspaceID || c.UserID != tc.who.UserID {
				t.Errorf("%s: lists %+v", name, c)
			}
		}
		if _, err := f.store.Append(ctx, tc.who, tc.target.ID, RoleUser, "injected", f.now.Add(time.Hour)); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: append: %v", name, err)
		}
		if err := f.store.Delete(ctx, tc.who, tc.target.ID); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: delete: %v", name, err)
		}
		// Deleting all of one's own conversations reaches no one else's.
		if len(list) == 0 {
			if n, err := f.store.DeleteAll(ctx, tc.who); err != nil || n != 0 {
				t.Errorf("%s: delete all: %d, %v", name, n, err)
			}
		}
		if after := f.snapshot(t); after != before {
			t.Fatalf("%s: rows changed\nbefore:\n%s\nafter:\n%s", name, before, after)
		}
	}

	// The owners still see exactly their own.
	if list, _ := f.store.List(ctx, f.a.owner, 0); titles(list) != "Alpha margins" {
		t.Fatalf("alpha owner lists %q", titles(list))
	}
	if list, _ := f.store.List(ctx, f.bothA, 0); titles(list) != "Shared person's alpha question" {
		t.Fatalf("shared person in alpha lists %q", titles(list))
	}
	if list, _ := f.store.List(ctx, f.bothB, 0); len(list) != 0 {
		t.Fatalf("shared person in bravo lists %q", titles(list))
	}
	if _, msgs, err := f.store.Get(ctx, f.a.owner, mine.ID); err != nil || len(msgs) != 2 {
		t.Fatalf("owner's own conversation: %d messages, %v", len(msgs), err)
	}

	// The database refuses a message filed under another person's or
	// another business's conversation, whatever the code does.
	for _, who := range []Person{f.a.member, f.bothB} {
		_, err := f.pool.Exec(ctx, `INSERT INTO aum_conversation_messages (conversation_id, workspace_id, user_id, role, body)
			VALUES ($1, $2, $3, 'user', 'x')`, mine.ID, who.WorkspaceID, who.UserID)
		if err == nil {
			t.Errorf("a message for %+v was stored under another's conversation", who)
		}
	}
}

func TestConversationRetentionPurge(t *testing.T) {
	ctx := context.Background()
	f := newConvFixture(t, "aum_conv_retention")
	old := f.now.Add(-DefaultRetention - time.Hour)
	stale := f.create(t, f.a.owner, "stale", old)
	f.say(t, f.a.owner, stale.ID, RoleUser, "old question", old)
	revived := f.create(t, f.a.member, "revived", old)
	f.say(t, f.a.member, revived.ID, RoleUser, "asked again today", f.now.Add(-time.Hour))
	staleB := f.create(t, f.b.owner, "stale bravo", old.Add(-48*time.Hour))
	fresh := f.create(t, f.b.member, "fresh", f.now.Add(-24*time.Hour))
	edge := f.create(t, f.a.owner, "edge", f.now.Add(-DefaultRetention))

	// A small batch removes the oldest first.
	n, err := f.store.Purge(ctx, f.now.Add(-DefaultRetention), 1)
	if err != nil || n != 1 {
		t.Fatalf("purge one: %d, %v", n, err)
	}
	if _, _, err := f.store.Get(ctx, f.b.owner, staleB.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("oldest not purged first: %v", err)
	}
	n, err = f.store.PurgeExpired(ctx, f.now, 0)
	if err != nil || n != 1 {
		t.Fatalf("purge expired: %d, %v", n, err)
	}
	if _, _, err := f.store.Get(ctx, f.a.owner, stale.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("stale conversation kept: %v", err)
	}
	if n := f.count(t, `SELECT count(*) FROM aum_conversation_messages WHERE conversation_id = $1`, stale.ID); n != 0 {
		t.Fatalf("%d messages of a purged conversation kept", n)
	}
	for _, k := range []struct {
		who Person
		c   Conversation
	}{{f.a.member, revived}, {f.b.member, fresh}, {f.a.owner, edge}} {
		if _, _, err := f.store.Get(ctx, k.who, k.c.ID); err != nil {
			t.Errorf("%q purged too early: %v", k.c.Title, err)
		}
	}
	// A shorter retention is honoured.
	if n, err := f.store.PurgeExpired(ctx, f.now, 2*time.Hour); err != nil || n != 2 {
		t.Fatalf("short retention purged %d, %v", n, err)
	}
	if list, _ := f.store.List(ctx, f.a.member, 0); titles(list) != "revived" {
		t.Fatalf("member keeps %q", titles(list))
	}
}

// Conversations go with the person's membership and with the business.
func TestConversationRemovedWithMembershipAndBusiness(t *testing.T) {
	ctx := context.Background()
	f := newConvFixture(t, "aum_conv_deletion")
	gone := f.create(t, f.a.member, "member's", f.now)
	f.say(t, f.a.member, gone.ID, RoleUser, "hi", f.now)
	elsewhere := f.create(t, f.bothB, "shared person in bravo", f.now)
	leaving := f.create(t, f.bothA, "shared person in alpha", f.now)
	kept := f.create(t, f.b.owner, "bravo's", f.now)
	f.say(t, f.b.owner, kept.ID, RoleUser, "still here", f.now)

	// Leaving one business removes the person's conversations there only.
	if _, err := f.pool.Exec(ctx, `DELETE FROM workspace_members WHERE workspace_id = $1 AND user_id = $2`,
		f.bothA.WorkspaceID, f.bothA.UserID); err != nil {
		t.Fatal(err)
	}
	if n := f.count(t, `SELECT count(*) FROM aum_conversations WHERE id = $1`, leaving.ID); n != 0 {
		t.Fatal("a conversation outlived its membership")
	}
	if _, _, err := f.store.Get(ctx, f.bothB, elsewhere.ID); err != nil {
		t.Fatalf("conversation in the other business lost: %v", err)
	}

	if err := repository.DeleteWorkspace(ctx, f.repos, f.a.ws, "owner@alpha.example"); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"aum_conversations", "aum_conversation_messages"} {
		if n := f.count(t, `SELECT count(*) FROM `+table+` WHERE workspace_id = $1`, f.a.ws); n != 0 {
			t.Errorf("%d rows of the deleted business left in %s", n, table)
		}
	}
	if _, msgs, err := f.store.Get(ctx, f.b.owner, kept.ID); err != nil || len(msgs) != 1 {
		t.Fatalf("other business's conversation: %d messages, %v", len(msgs), err)
	}
}

// The background job purges on start, without waiting for the first tick.
func TestConversationRunRetention(t *testing.T) {
	f := newConvFixture(t, "aum_conv_run_retention")
	now := time.Now()
	expired := f.create(t, f.a.owner, "expired", now.Add(-DefaultRetention-time.Hour))
	live := f.create(t, f.a.owner, "live", now)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		f.store.RunRetention(ctx, time.Hour, DefaultRetention)
		close(done)
	}()
	deadline := time.Now().Add(10 * time.Second)
	for f.count(t, `SELECT count(*) FROM aum_conversations WHERE id = $1`, expired.ID) != 0 {
		if time.Now().After(deadline) {
			t.Fatal("the retention job did not purge an expired conversation")
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	<-done
	if n := f.count(t, `SELECT count(*) FROM aum_conversations WHERE id = $1`, live.ID); n != 1 {
		t.Fatal("the retention job purged a live conversation")
	}
}
