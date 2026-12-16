package live

import (
	"strings"
	"testing"
	"time"

	"github.com/garywhat/devinmonitor/internal/model"
)

func metricCopy(node int, messageID, requestID string, at time.Time, ttft, total, rate float64) model.Message {
	return model.Message{
		NodeID:       node,
		Role:         "assistant",
		CreatedAt:    at,
		MessageID:    messageID,
		RequestID:    requestID,
		FinishReason: "stop",
		Metrics: &model.Metrics{
			TTFTMs:       ttft,
			TotalTimeMs:  total,
			InputTokens:  100,
			OutputTokens: 50,
			TokensPerSec: rate,
		},
	}
}

func TestRecentRequestsDeduplicatesMessageNodeCopies(t *testing.T) {
	base := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	s := &model.Session{Messages: []model.Message{
		metricCopy(1, "m1", "r1", base, 1000, 5000, 42),
		metricCopy(2, "m1", "r1", base, 1000, 5000, 42), // final copy of m1
		metricCopy(3, "m2", "r2", base.Add(time.Minute), 1100, 5100, 43),
		metricCopy(4, "m2", "r2", base.Add(time.Minute), 1100, 5100, 43), // final copy of m2
	}}

	reqs := model_{}.recentRequests(s, 8)
	if len(reqs) != 2 {
		t.Fatalf("recentRequests len = %d, want 2 logical requests: %+v", len(reqs), reqs)
	}
	if reqs[0].idx != 3 || reqs[1].idx != 1 {
		t.Errorf("newest-first indexes = [%d %d], want [3 1]", reqs[0].idx, reqs[1].idx)
	}
}

func TestUniqueAssistantMetricMessagesFallsBackToRequestAndNode(t *testing.T) {
	base := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	byRequest1 := metricCopy(1, "", "same-request", base, 1000, 5000, 42)
	byRequest2 := metricCopy(2, "", "same-request", base, 1000, 5000, 42)
	byNode1 := metricCopy(3, "", "", base, 1000, 5000, 42)
	byNode2 := metricCopy(4, "", "", base, 1000, 5000, 42)

	got := uniqueAssistantMetricMessages([]model.Message{byRequest1, byRequest2, byNode1, byNode2})
	if len(got) != 3 {
		t.Fatalf("unique messages = %d, want 3 (request fallback once + two node identities)", len(got))
	}
}

func TestStreamAndRollingRateLabelsAreDistinct(t *testing.T) {
	base := time.Now().Add(-2 * time.Second)
	s := &model.Session{Messages: []model.Message{
		metricCopy(1, "m1", "r1", base, 1000, 1000, 42),
		metricCopy(2, "m2", "r2", base.Add(time.Second), 1000, 1000, 42),
	}}
	m := model_{}

	stream := stripANSI(m.renderStream(s, 100))
	if !strings.Contains(stream, "decode 42 tok/s") {
		t.Errorf("stream does not label the per-request instantaneous decode rate distinctly:\n%s", stream)
	}

	tokens := stripANSI(m.renderTokens(s, 100))
	if !strings.Contains(tokens, "60s rate") {
		t.Errorf("token panel does not label the rolling throughput window:\n%s", tokens)
	}
	if strings.Contains(tokens, "decode") {
		t.Errorf("token panel conflates rolling throughput with per-request decode rate:\n%s", tokens)
	}
}

func TestLatencyPanelIncludesDecodeRateUnit(t *testing.T) {
	base := time.Now().Add(-2 * time.Second)
	s := &model.Session{Messages: []model.Message{
		metricCopy(1, "m1", "r1", base, 1000, 1000, 42),
	}}

	latency := stripANSI(model_{}.renderLatency(s, 100))
	if !strings.Contains(latency, "decode p50=42 tok/s") {
		t.Errorf("latency panel does not include the tok/s unit for decode rate:\n%s", latency)
	}
}
