package reader

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/garywhat/devinmonitor/internal/model"
)

func insertLiveFixtureSession(t *testing.T, db *sql.DB, id string, ts int64, messages int) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO sessions
		(id, working_directory, backend_type, model, agent_mode, created_at,
		 last_activity_at, title, hidden, metadata)
		VALUES (?,?,?,?,?,?,?,?,?,?)`,
		id, "/tmp/p", "devin", "swe-1-7", "normal", ts, ts, id, 0, `{}`); err != nil {
		t.Fatalf("insert session %s: %v", id, err)
	}
	for node := 1; node <= messages; node++ {
		stamp := time.Unix(ts+int64(node)-1, 0).UTC().Format(time.RFC3339Nano)
		msg := map[string]any{
			"message_id": fmt.Sprintf("m-%s-%d", id, node),
			"role":       "assistant",
			"content":    "x",
			"metadata": map[string]any{
				"request_id": fmt.Sprintf("r-%s-%d", id, node),
				"created_at": stamp,
				"metrics": map[string]any{
					"input_tokens":  1,
					"output_tokens": 1,
				},
			},
		}
		raw, err := json.Marshal(msg)
		if err != nil {
			t.Fatalf("marshal message: %v", err)
		}
		if _, err := db.Exec(`INSERT INTO message_nodes
			(session_id, node_id, chat_message, created_at) VALUES (?,?,?,?)`,
			id, node, string(raw), ts); err != nil {
			t.Fatalf("insert message %s/%d: %v", id, node, err)
		}
	}
}

func openLiveFixture(t *testing.T, sessions int, messages int) (string, *sql.DB) {
	t.Helper()
	dir := t.TempDir()
	writeFixtureTo(t, dir, MaxSupportedSchema)
	path := filepath.Join(dir, "sessions.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatalf("open fixture: %v", err)
	}
	if _, err := db.Exec(`DELETE FROM sessions`); err != nil {
		t.Fatalf("clear fixture sessions: %v", err)
	}
	base := int64(1700000000)
	for i := 0; i < sessions; i++ {
		insertLiveFixtureSession(t, db, fmt.Sprintf("s%03d", i), base+int64(i)*60, messages)
	}
	return dir, db
}

func TestLiveReaderPreloadsOnlyRecentSessions(t *testing.T) {
	dir, db := openLiveFixture(t, 25, 1)
	defer db.Close()

	r, err := Open(dir)
	if err != nil {
		t.Fatalf("open reader: %v", err)
	}
	defer r.Close()

	live := NewLiveReader(r, 5)
	ss, err := live.Sessions()
	if err != nil {
		t.Fatalf("first Sessions: %v", err)
	}
	if len(ss) != 1 || ss[0].ID != "s024" {
		t.Fatalf("first poll IDs = %+v, want only newest session [s024]", sessionIDs(ss))
	}

	// Later polls warm the bounded working set in the background.
	ss, err = live.Sessions()
	if err != nil {
		t.Fatalf("second Sessions: %v", err)
	}
	if len(ss) != 5 {
		t.Fatalf("live sessions = %d, want preload limit 5", len(ss))
	}
	for i, want := range []string{"s024", "s023", "s022", "s021", "s020"} {
		if ss[i].ID != want {
			t.Errorf("session[%d] = %s, want %s", i, ss[i].ID, want)
		}
		if len(ss[i].Messages) != 1 {
			t.Errorf("session %s messages = %d, want 1", ss[i].ID, len(ss[i].Messages))
		}
	}
}

func TestLiveReaderIncludesNewRecentSessionAndReloadsChanges(t *testing.T) {
	dir, db := openLiveFixture(t, 3, 1)
	defer db.Close()

	r, err := Open(dir)
	if err != nil {
		t.Fatalf("open reader: %v", err)
	}
	defer r.Close()
	live := NewLiveReader(r, 2)
	ss, err := live.Sessions()
	if err != nil {
		t.Fatalf("initial Sessions: %v", err)
	}
	if len(ss) != 1 || ss[0].ID != "s002" {
		t.Fatalf("initial IDs = %+v, want only newest session [s002]", sessionIDs(ss))
	}

	insertLiveFixtureSession(t, db, "s003", 1700000000+3*60, 1)
	if _, err := db.Exec(`UPDATE sessions SET last_activity_at = ? WHERE id = ?`,
		1700000000+4*60, "s001"); err != nil {
		t.Fatalf("touch s001: %v", err)
	}

	// Change s001's message fingerprint without changing its metadata order.
	// The new row must be decoded even though s001 was already cached.
	row := db.QueryRow(`SELECT COALESCE(MAX(node_id),0) FROM message_nodes WHERE session_id = 's001'`)
	var maxNode int
	if err := row.Scan(&maxNode); err != nil {
		t.Fatalf("max node: %v", err)
	}
	inserted := fmt.Sprintf(`{"message_id":"m-s001-extra","role":"assistant","content":"x","metadata":{"created_at":"%s","metrics":{"input_tokens":1,"output_tokens":1}}}`,
		time.Unix(1700000000+4*60, 0).UTC().Format(time.RFC3339Nano))
	if _, err := db.Exec(`INSERT INTO message_nodes (session_id,node_id,chat_message,created_at) VALUES (?,?,?,?)`,
		"s001", maxNode+1, inserted, 1700000000+4*60); err != nil {
		t.Fatalf("insert extra message: %v", err)
	}

	ss, err = live.Sessions()
	if err != nil {
		t.Fatalf("second Sessions: %v", err)
	}
	if len(ss) != 2 {
		t.Fatalf("second live sessions = %d, want preload limit 2", len(ss))
	}
	byID := map[string]int{}
	for _, s := range ss {
		byID[s.ID] = len(s.Messages)
	}
	if byID["s001"] != 2 {
		t.Errorf("s001 decoded messages = %d, want 2 after fingerprint change", byID["s001"])
	}
	if byID["s003"] != 1 {
		t.Errorf("s003 decoded messages = %d, want 1 for new recent session", byID["s003"])
	}
}

func TestLiveReaderRanksWorkingSetByMessageActivity(t *testing.T) {
	dir, db := openLiveFixture(t, 4, 1)
	defer db.Close()

	// Devin's maintenance can batch-rewrite sessions.last_activity_at on old
	// rows. Include s002 (which belongs in the top-2 working set) as well as
	// older sessions outside it: neither selection nor the returned ordering
	// may let stale last_activity_at values jump ahead of s003.
	staleBatch := int64(1700000000 + 3600)
	if _, err := db.Exec(`UPDATE sessions SET last_activity_at = ? WHERE id IN ('s000','s001','s002')`, staleBatch); err != nil {
		t.Fatalf("batch-touch old sessions: %v", err)
	}
	// An old session with no message rows must not win either: its
	// last_activity_at is the same maintenance-controlled value.
	if _, err := db.Exec(`INSERT INTO sessions
		(id, working_directory, backend_type, model, agent_mode, created_at,
		 last_activity_at, title, hidden, metadata)
		VALUES (?,?,?,?,?,?,?,?,?,?)`,
		"empty-stale", "/tmp/p", "devin", "swe-1-7", "normal",
		int64(1700000000-3600), int64(1700000000+7200), "empty-stale", 0, `{}`); err != nil {
		t.Fatalf("insert stale empty session: %v", err)
	}

	r, err := Open(dir)
	if err != nil {
		t.Fatalf("open reader: %v", err)
	}
	defer r.Close()

	live := NewLiveReader(r, 2)
	ss, err := live.Sessions()
	if err != nil {
		t.Fatalf("first Sessions: %v", err)
	}
	if len(ss) != 1 || ss[0].ID != "s003" {
		t.Fatalf("first poll IDs = %+v, want the message-newest session [s003]", sessionIDs(ss))
	}

	ss, err = live.Sessions()
	if err != nil {
		t.Fatalf("second Sessions: %v", err)
	}
	if len(ss) != 2 || ss[0].ID != "s003" || ss[1].ID != "s002" {
		t.Fatalf("working set IDs = %+v, want [s003 s002] without batch-touched stale sessions", sessionIDs(ss))
	}
}

func TestLiveFingerprintActivityUsesCanonicalUTC(t *testing.T) {
	offset, ok := parseRFC3339("2026-01-01T08:00:00+08:00")
	if !ok {
		t.Fatal("failed to parse offset fixture timestamp")
	}
	utc, ok := parseRFC3339("2026-01-01T00:00:00Z")
	if !ok {
		t.Fatal("failed to parse UTC fixture timestamp")
	}

	a := sessionFingerprint{count: 1, maxNode: 1, activityAt: canonicalActivityTime(offset)}
	b := sessionFingerprint{count: 1, maxNode: 1, activityAt: canonicalActivityTime(utc)}
	if a != b {
		t.Fatalf("fingerprints for the same instant differ: %+v vs %+v", a, b)
	}
}

func TestLiveReaderFullHistoryLoadsAllSessions(t *testing.T) {
	dir, db := openLiveFixture(t, 6, 1)
	defer db.Close()

	r, err := Open(dir)
	if err != nil {
		t.Fatalf("open reader: %v", err)
	}
	defer r.Close()

	ss, err := NewLiveReader(r, LiveFullHistory).Sessions()
	if err != nil {
		t.Fatalf("Sessions: %v", err)
	}
	if len(ss) != 6 {
		t.Fatalf("full-history sessions = %d, want 6", len(ss))
	}
}

func sessionIDs(ss []model.Session) []string {
	ids := make([]string, len(ss))
	for i, s := range ss {
		ids[i] = s.ID
	}
	return ids
}
