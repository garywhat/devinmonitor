package reader

import (
	"path/filepath"
	"testing"

	"github.com/garywhat/devinmonitor/internal/report"
)

// TestTranscriptSessionIsVisibleToMessageBasedReports guards the P1 fix for
// the half-wired second source.
//
// A transcript-only session used to exist as session-level totals only: the
// sessions list and `cost` counted it while daily/models -- which aggregate
// messages -- silently skipped it, so two commands disagreed about the same
// machine. Each agent step must now become an assistant message with the
// step's metrics, and the cache-inclusive prompt must be converted the same
// way the database reader does.
func TestTranscriptSessionIsVisibleToMessageBasedReports(t *testing.T) {
	dir := t.TempDir()
	writeTranscript(t, dir, "tx-1.json", transcriptWithNumberStepID)

	sessions, skipped, err := loadTranscriptSessions(filepath.Join(dir, "transcripts"))
	if err != nil || skipped != 0 {
		t.Fatalf("loadTranscriptSessions: sessions=%d skipped=%d err=%v", len(sessions), skipped, err)
	}
	if len(sessions) != 1 {
		t.Fatalf("sessions = %d, want 1", len(sessions))
	}
	s := sessions[0]
	if len(s.Messages) != 2 {
		t.Fatalf("messages = %d, want one per agent step (2)", len(s.Messages))
	}
	if s.AssistantCount != 2 {
		t.Errorf("AssistantCount = %d, want 2", s.AssistantCount)
	}
	// ATIF prompt_tokens includes cached tokens: 1000-900 + 2000-1500 = 600
	// uncached input, 2400 cache reads, 150 completion tokens.
	if s.InputTokens != 600 || s.CacheRead != 2400 || s.OutputTokens != 150 {
		t.Errorf("tokens = input %d cache %d output %d, want 600/2400/150",
			s.InputTokens, s.CacheRead, s.OutputTokens)
	}
	if s.ToolCalls["read"] != 2 || s.ToolCalls["write"] != 1 {
		t.Errorf("tool calls = %v, want read:2 write:1", s.ToolCalls)
	}

	// The message-based daily report must contain the recovered session, with
	// the same token total the session-level fields carry.
	daily := report.BuildDaily(sessions)
	if len(daily) == 0 {
		t.Fatal("daily buckets = 0, transcript session invisible to daily")
	}
	var total int64
	for _, row := range daily {
		total += row.InputTok + row.OutputTok + row.CacheRead + row.CacheWrite
	}
	if want := s.TokenTotal(); total != want {
		t.Errorf("daily tokens = %d, want %d (session total)", total, want)
	}
	// models and projects aggregate differently again; all three views must
	// carry the same tokens or the machine has two answers to one question.
	models := report.BuildModelRows(sessions)
	var modelTokens int64
	for _, row := range models {
		modelTokens += row.InputTok + row.OutputTok + row.CacheRead + row.CacheWrite
	}
	if modelTokens != s.TokenTotal() {
		t.Errorf("models tokens = %d, want %d (session total)", modelTokens, s.TokenTotal())
	}
	projects := report.BuildProjectRows(sessions)
	var projectTokens int64
	for _, row := range projects {
		projectTokens += row.InputTok + row.OutputTok + row.CacheRead + row.CacheWrite
	}
	if projectTokens != s.TokenTotal() {
		t.Errorf("projects tokens = %d, want %d (session total)", projectTokens, s.TokenTotal())
	}
	if report.SessionCostUnknown(&s) != true {
		t.Error("transcript session should report unknown cost, not free")
	}
}
