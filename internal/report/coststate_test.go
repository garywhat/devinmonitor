package report

import (
	"testing"

	"github.com/garywhat/devinmonitor/internal/model"
)

// TestSessionCostDistinguishesFreeFromUnknown pins the honesty rule: a model
// with no price is not a free model. Before this, LookupPricing's zero value
// made every unpriced model print "free" in sessions/models/exports.
func TestSessionCostDistinguishesFreeFromUnknown(t *testing.T) {
	unknown := &model.Session{Model: "unheard-of-model", InputTokens: 1_000_000, OutputTokens: 100_000}
	cost, est, unk := SessionCostInfo(unknown)
	if cost != 0 || est || !unk {
		t.Errorf("unknown model = (%v,%v,%v), want (0,false,true)", cost, est, unk)
	}
	if got := FormatCostState(cost, false, unk); got != "n/a" {
		t.Errorf("FormatCostState(unknown) = %q, want n/a", got)
	}
	if !SessionCostUnknown(unknown) {
		t.Error("SessionCostUnknown = false, want true")
	}

	free := &model.Session{Model: "glm-5-2", InputTokens: 1_000_000}
	cost, est, unk = SessionCostInfo(free)
	if cost != 0 || !est || unk {
		t.Errorf("free model = (%v,%v,%v), want (0,true,false)", cost, est, unk)
	}
	if got := FormatCostState(cost, true, unk); got != "free" {
		t.Errorf("FormatCostState(free) = %q, want free", got)
	}

	paid := &model.Session{Model: "claude-sonnet-4-5", InputTokens: 1_000_000, OutputTokens: 1_000_000}
	cost, est, unk = SessionCostInfo(paid)
	if cost <= 0 || !est || unk {
		t.Errorf("priced model = (%v,%v,%v), want positive estimate", cost, est, unk)
	}
}

// TestSessionRowCarriesSource keeps the second source visible to JSON
// consumers instead of silently mixing transcript rows with database rows.
func TestSessionRowCarriesSource(t *testing.T) {
	rows := BuildSessionRows([]model.Session{
		{ID: "db", Model: "claude-sonnet-4-5", Source: model.SourceSessionsDB},
		{ID: "tx", Model: "unheard-of-model", Source: model.SourceTranscript},
	})
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2", len(rows))
	}
	byID := map[string]SessionRow{}
	for _, r := range rows {
		byID[r.ID] = r
	}
	if byID["db"].Source != "sessions_db" {
		t.Errorf("db source = %q", byID["db"].Source)
	}
	if byID["tx"].Source != "transcript" || !byID["tx"].CostUnknown {
		t.Errorf("transcript row = %+v, want source transcript and unknown cost", byID["tx"])
	}
}
