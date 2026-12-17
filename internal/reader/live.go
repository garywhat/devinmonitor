package reader

import (
	"sort"
	"sync"
	"time"

	"github.com/garywhat/devinmonitor/internal/model"
)

// LiveReader wraps a Reader and serves the session list for the real-time live
// dashboard without decoding every historical session on startup or re-loading
// every session's full message history on every poll.
//
// A full Sessions() on a large session database can take seconds because it
// loads and JSON-decodes every message node. LiveReader therefore bounds the
// default working set to recent database sessions and uses a cheap per-session
// fingerprint (message count + max node_id): on each poll it re-fingerprints
// all sessions (~ms) and only re-loads messages for working-set sessions whose
// fingerprint changed. The same covering-index aggregate also probes each
// session's newest node for a message-level activity timestamp, because
// sessions.last_activity_at can be batch-rewritten by Devin's maintenance.
// When nothing changes, a poll is effectively free.
type LiveReader struct {
	inner Reader

	// preloadSessions is the number of most recently active database sessions
	// whose message histories live mode decodes. Zero or negative means the
	// legacy full-history behavior.
	preloadSessions int

	mu           sync.Mutex
	fingerprints map[string]sessionFingerprint // sessionID -> fingerprint
	sessions     []model.Session               // cached, newest-first
	loaded       bool
}

type sessionFingerprint struct {
	count      int
	maxNode    int
	activityAt time.Time
}

// canonicalActivityTime makes fingerprints safe for struct equality: time.Time
// values for the same instant otherwise compare unequal when their locations or
// monotonic readings differ.
func canonicalActivityTime(t time.Time) time.Time {
	return t.Round(0).UTC()
}

const (
	// DefaultLivePreloadSessions keeps startup proportional to the sessions a
	// user can actually watch, rather than to every message ever written.
	// Ten recent sessions is enough for session cycling while still being a
	// small fraction of long-lived installations.
	DefaultLivePreloadSessions = 10

	// LiveFullHistory disables the recent-session preload limit. It preserves
	// the original live behavior, including transcript-recovered history.
	LiveFullHistory = 0
)

// NewLiveReader wraps r with incremental session caching. By default it loads
// only the DefaultLivePreloadSessions most recently active sessions. Pass
// LiveFullHistory as the optional second argument to retain the legacy
// full-history behavior.
func NewLiveReader(r Reader, preloadSessions ...int) *LiveReader {
	preload := DefaultLivePreloadSessions
	if len(preloadSessions) > 0 {
		preload = preloadSessions[0]
	}
	return &LiveReader{
		inner:           r,
		preloadSessions: preload,
		fingerprints:    map[string]sessionFingerprint{},
	}
}

// innerType is the concrete session reader the fingerprint query needs.
// We assert to *v1Reader at runtime and fall back to a full reload otherwise.
func (lr *LiveReader) fingerprintAll() (map[string]sessionFingerprint, error) {
	v, ok := lr.inner.(*v1Reader)
	if !ok {
		// Schema unknown to us; signal "reload everything" by returning empty.
		return nil, nil
	}
	rows, err := v.db.Query(`
		SELECT g.session_id, g.node_count, g.max_node,
		       latest.created_at,
		       COALESCE(CASE WHEN json_valid(latest.chat_message)
		                     THEN CAST(json_extract(latest.chat_message, '$.metadata.created_at') AS TEXT)
		                     ELSE '' END, '')
		FROM (
			SELECT session_id, COUNT(*) AS node_count, MAX(node_id) AS max_node
			FROM message_nodes GROUP BY session_id
		) g
		JOIN message_nodes latest
		  ON latest.session_id = g.session_id AND latest.node_id = g.max_node`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]sessionFingerprint{}
	for rows.Next() {
		var sid string
		var fp sessionFingerprint
		var columnCreated int64
		var metadataCreated string
		if err := rows.Scan(&sid, &fp.count, &fp.maxNode, &columnCreated, &metadataCreated); err != nil {
			return nil, err
		}
		if t, ok := parseRFC3339(metadataCreated); ok {
			fp.activityAt = canonicalActivityTime(t)
		} else {
			fp.activityAt = canonicalActivityTime(tsToTime(columnCreated))
		}
		out[sid] = fp
	}
	return out, rows.Err()
}

// Sessions returns the live working set, re-loading only sessions whose
// message set changed since the last call. The default working set is the
// most recently active database sessions; LiveFullHistory keeps the legacy
// behavior of loading all database and transcript history.
func (lr *LiveReader) Sessions() ([]model.Session, error) {
	v, ok := lr.inner.(*v1Reader)
	if !ok || lr.preloadSessions <= 0 {
		return lr.sessionsFull()
	}
	return lr.sessionsRecent(v)
}

func liveSelectionActivity(meta model.Session, fps map[string]sessionFingerprint) time.Time {
	if fp, ok := fps[meta.ID]; ok && !fp.activityAt.IsZero() {
		return fp.activityAt
	}
	return meta.CreatedAt
}

// sessionsRecent maintains a bounded working set of recent database sessions.
// Session metadata and fingerprints are cheap index-backed queries; the
// expensive JSON message decode happens only for sessions inside the working
// set whose fingerprint changed.
func (lr *LiveReader) sessionsRecent(v *v1Reader) ([]model.Session, error) {
	fps, err := lr.fingerprintAll()
	if err != nil {
		return nil, err
	}
	metas, err := v.querySessionRows()
	if err != nil {
		return nil, err
	}
	lr.mu.Lock()
	defer lr.mu.Unlock()

	// The first poll is on the interactive startup path. Decode only the
	// newest session so the dashboard can render immediately; subsequent polls
	// expand the cached working set in the background.
	limit := lr.preloadSessions
	if !lr.loaded && limit > 1 {
		limit = 1
	}
	// Rank candidates by the newest message's own timestamp, not by
	// sessions.last_activity_at: Devin's maintenance occasionally rewrites the
	// column on many old sessions in one batch. The probe above reads only the
	// newest node per session, so this does not reintroduce a history decode.
	// Sessions without message rows fall back to creation time; their
	// last_activity_at is the maintenance-controlled value being avoided here.
	sort.SliceStable(metas, func(i, j int) bool {
		return liveSelectionActivity(metas[i], fps).After(liveSelectionActivity(metas[j], fps))
	})
	if len(metas) > limit {
		metas = metas[:limit]
	}

	cachedByID := map[string]model.Session{}
	for _, s := range lr.sessions {
		cachedByID[s.ID] = s
	}

	out := make([]model.Session, 0, len(metas))
	nextFingerprints := make(map[string]sessionFingerprint, len(metas))
	for _, meta := range metas {
		id := meta.ID
		fp := fps[id] // zero for sessions with no message rows yet
		cached, hasCached := cachedByID[id]
		if hasCached && lr.fingerprints[id] == fp {
			out = append(out, cached)
			nextFingerprints[id] = fp
			continue
		}

		s, err := lr.inner.Session(id)
		if err != nil {
			if hasCached {
				// Keep the last good copy on a transient read error, but do not
				// advance its fingerprint so the next poll retries.
				out = append(out, cached)
				nextFingerprints[id] = lr.fingerprints[id]
				continue
			}
			return nil, err
		}
		out = append(out, *s)
		nextFingerprints[id] = fp
	}

	// Keep metas' liveSelectionActivity order: v1Reader.Session only overrides
	// LastActivityAt when LastMessageAt.After(CreatedAt), leaving empty and
	// same-second single-message sessions on sessions.last_activity_at;
	// re-sorting by it here would let maintenance-rewritten rows jump ahead.
	lr.sessions = out
	lr.fingerprints = nextFingerprints
	lr.loaded = true
	return out, nil
}

// sessionsFull is the original unbounded live reader path. It is retained for
// --full-history and for non-v1 readers where the cheap metadata/fingerprint
// contract is unavailable.
func (lr *LiveReader) sessionsFull() ([]model.Session, error) {
	fps, err := lr.fingerprintAll()
	if err != nil {
		return nil, err
	}
	if fps == nil {
		// Not a schema we can fingerprint cheaply: fall back to full reload.
		return lr.inner.Sessions()
	}

	lr.mu.Lock()
	defer lr.mu.Unlock()

	changed := map[string]bool{}
	if !lr.loaded {
		// First poll: we must load everything.
		for id := range fps {
			changed[id] = true
		}
	} else {
		for id, fp := range fps {
			if old, ok := lr.fingerprints[id]; !ok || old != fp {
				changed[id] = true
			}
		}
		// Sessions that disappeared from the DB (deleted) become stale; drop them.
	}

	if !lr.loaded {
		// Full load path.
		all, err := lr.inner.Sessions()
		if err != nil {
			return nil, err
		}
		lr.sessions = all
		lr.loaded = true
		for i := range all {
			id := all[i].ID
			if fp, ok := fps[id]; ok {
				lr.fingerprints[id] = fp
			}
		}
		return lr.sessions, nil
	}

	if len(changed) == 0 {
		// Nothing changed; serve the cache. Fast path (~ms).
		return lr.sessions, nil
	}

	// Reload only the sessions whose fingerprints changed. Build a working
	// set of session ids to keep, dropping any that are no longer present.
	keep := map[string]bool{}
	for id := range fps {
		keep[id] = true
	}
	var kept []model.Session
	for _, s := range lr.sessions {
		if keep[s.ID] {
			kept = append(kept, s)
		}
	}
	lr.sessions = kept

	byID := map[string]model.Session{}
	for _, s := range lr.sessions {
		byID[s.ID] = s
	}
	for id := range changed {
		if !keep[id] {
			continue
		}
		s, err := lr.inner.Session(id)
		if err != nil {
			// A session we couldn't reload (e.g. transient); keep the old one.
			continue
		}
		byID[id] = *s
		lr.fingerprints[id] = fps[id]
	}
	// Rebuild the slice (order is not guaranteed by the map iteration).
	out := make([]model.Session, 0, len(byID))
	for _, s := range byID {
		out = append(out, s)
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].LastActivityAt.After(out[j].LastActivityAt)
	})
	lr.sessions = out
	return out, nil
}

// Session delegates directly to the inner reader.
func (lr *LiveReader) Session(id string) (*model.Session, error) { return lr.inner.Session(id) }

// SchemaVersion delegates to the inner reader.
func (lr *LiveReader) SchemaVersion() int { return lr.inner.SchemaVersion() }

// DBPath delegates to the inner reader.
func (lr *LiveReader) DBPath() string { return lr.inner.DBPath() }

// Close delegates to the inner reader.
func (lr *LiveReader) Close() error { return lr.inner.Close() }

// compile-time check that LiveReader satisfies Reader.
var _ Reader = (*LiveReader)(nil)
