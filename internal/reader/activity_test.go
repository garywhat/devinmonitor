package reader

import (
	"database/sql"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/garywhat/devinmonitor/internal/model"
	"github.com/garywhat/devinmonitor/internal/report"
)

// TestLastActivityUsesNewestMessage guards the P0 fix for the ghost cost row.
//
// sessions.last_activity_at is batch-overwritten by Devin's background
// maintenance. Bucketing a session's cost by that column puts a paid session
// on a day with zero requests (and hides the real activity day as "free"),
// while durations stretch to weeks. The reader must replace it with the
// newest message timestamp once messages are loaded.
func TestLastActivityUsesNewestMessage(t *testing.T) {
	dir := t.TempDir()
	writeFixtureTo(t, dir, MaxSupportedSchema)

	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "sessions.db"))
	if err != nil {
		t.Fatalf("open fixture: %v", err)
	}
	defer db.Close()

	created := time.Date(2026, 8, 5, 9, 0, 0, 0, time.UTC)
	lastMessage := time.Date(2026, 8, 5, 10, 0, 0, 0, time.UTC)
	ghost := time.Date(2026, 9, 20, 23, 20, 0, 0, time.UTC)
	if _, err := db.Exec(`INSERT INTO sessions
		(id, working_directory, backend_type, model, agent_mode, created_at,
		 last_activity_at, title, hidden, metadata)
		VALUES (?,?,?,?,?,?,?,?,?,?)`,
		"s2", "/work/api", "cli", "swe-1.7", "normal",
		created.Unix(), ghost.Unix(), "probe", 0,
		`{"total_credit_cost":42}`); err != nil {
		t.Fatalf("insert session: %v", err)
	}
	msg := map[string]any{
		"message_id": "m1",
		"role":       "assistant",
		"content":    "hi",
		"metadata": map[string]any{
			"request_id": "r1",
			"created_at": lastMessage.Format(time.RFC3339Nano),
			"metrics": map[string]any{
				"input_tokens":  1000000,
				"output_tokens": 100000,
			},
			"generation_model": "swe-1.7",
		},
	}
	raw, _ := json.Marshal(msg)
	if _, err := db.Exec(`INSERT INTO message_nodes
		(session_id, node_id, chat_message, created_at) VALUES (?,?,?,?)`,
		"s2", 1, string(raw), ghost.Unix()); err != nil {
		t.Fatalf("insert message: %v", err)
	}

	r, err := Open(dir)
	if err != nil {
		t.Fatalf("open reader: %v", err)
	}
	defer r.Close()
	ss, err := r.Sessions()
	if err != nil {
		t.Fatalf("Sessions: %v", err)
	}
	if len(ss) != 2 {
		t.Fatalf("sessions = %d, want 2 (fixture s1 + our s2)", len(ss))
	}
	sess := ss[0]
	for i := range ss {
		if ss[i].ID == "s2" {
			sess = ss[i]
		}
	}
	if got := sess.LastActivityAt; !got.Equal(lastMessage) {
		t.Errorf("LastActivityAt = %s, want the last message %s", got, lastMessage)
	}
	if got := sess.LastActivityAt.Sub(sess.CreatedAt); got != time.Hour {
		t.Errorf("duration = %s, want 1h", got)
	}

	rows := report.BuildDaily([]model.Session{sess})
	if len(rows) != 1 {
		t.Fatalf("daily buckets = %d, want only the real activity day: %+v", len(rows), rows)
	}
	if rows[0].Label != "2026-08-05" {
		t.Errorf("bucket = %s, want 2026-08-05 (no ghost row)", rows[0].Label)
	}
	if rows[0].Cost != 42 {
		t.Errorf("cost = %v, want 42 on the activity day", rows[0].Cost)
	}
	if rows[0].Requests != 1 {
		t.Errorf("requests = %d, want 1", rows[0].Requests)
	}
}
