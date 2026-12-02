package harness

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"path/filepath"
	"time"
)

// RetainedSummaryProtocol identifies exact, record-body-free discovery summaries.
const RetainedSummaryProtocol = "ky-retained-summary-v1"

// RetainedSnapshot contains saved evidence, never an execution or a control handle.
type RetainedSnapshot struct {
	Protocol        string            `json:"protocol"`
	SummaryProtocol string            `json:"summary_protocol,omitempty"`
	Store           string            `json:"store_id"`
	Conversations   []Session         `json:"conversations"`
	Records         []Record          `json:"records,omitempty"`
	Summaries       []RetainedSummary `json:"summaries,omitempty"`
}

// RetainedSummaryRequest pins the inventory identities selected by a reader.
// Directory must match before any records for that conversation are read.
type RetainedSummaryRequest struct {
	Store         string                  `json:"store_id"`
	Conversations []RetainedSummaryTarget `json:"conversations"`
}

// RetainedSummaryTarget selects one saved conversation, never a live execution.
type RetainedSummaryTarget struct {
	ID        string `json:"conversation_id"`
	Directory string `json:"directory"`
}

// RetainedSummary fingerprints the JSON array of original ordered records.
// RunEnded is the latest valid positive native run-ended timestamp, not mtime.
// Error leaves the affected conversation unqualified without losing its peers.
type RetainedSummary struct {
	Conversation Session `json:"conversation"`
	Revision     string  `json:"revision,omitempty"`
	RunEnded     string  `json:"run_ended,omitempty"`
	Error        string  `json:"error,omitempty"`
}

// ReadRetained opens only an existing database, without schema changes, owner
// locks, recovery, configuration, providers or tools. One transaction qualifies
// the store identity and all returned evidence together, including during resume.
func ReadRetained(ctx context.Context, directory, conversation string) (RetainedSnapshot, error) {
	return readRetained(ctx, directory, conversation, nil)
}

// ReadRetainedSummaries qualifies and summarizes only the requested conversations
// in one read transaction. It never reads records for unrequested or moved targets.
func ReadRetainedSummaries(ctx context.Context, directory string, request RetainedSummaryRequest) (RetainedSnapshot, error) {
	seen := map[string]bool{}
	if request.Store == "" || len(request.Conversations) == 0 {
		return RetainedSnapshot{}, errors.New("summary requires store and conversations")
	}
	for _, target := range request.Conversations {
		if target.ID == "" || !filepath.IsAbs(target.Directory) || seen[target.ID] {
			return RetainedSnapshot{}, errors.New("invalid or duplicate summary target")
		}
		seen[target.ID] = true
	}
	return readRetained(ctx, directory, "", &request)
}

func readRetained(ctx context.Context, directory, conversation string, summary *RetainedSummaryRequest) (RetainedSnapshot, error) {
	result := RetainedSnapshot{Protocol: "ky-retained-v1", SummaryProtocol: RetainedSummaryProtocol, Conversations: []Session{}}
	u := url.URL{Scheme: "file", Path: filepath.Join(directory, "history.db"), RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return result, err
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, "PRAGMA query_only=ON; PRAGMA busy_timeout=5000"); err != nil {
		return result, err
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return result, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := tx.QueryRowContext(ctx, "SELECT value FROM metadata WHERE key='store_id'").Scan(&result.Store); err != nil {
		return result, err
	}
	if result.Store == "" {
		return result, errors.New("missing retained store identity")
	}
	if summary != nil && summary.Store != result.Store {
		return result, errors.New("retained store changed")
	}
	// These optional tables were added after the original saved-history schema.
	// Read their presence instead of migrating an older store just to inspect it.
	provider, title, joins := "''", "'',''", ""
	for _, table := range []string{"session_providers", "session_titles"} {
		var count int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?", table).Scan(&count); err != nil {
			return result, err
		}
		if count == 0 {
			continue
		}
		if table == "session_providers" {
			provider = "COALESCE(p.provider,'')"
			joins += " LEFT JOIN session_providers p ON p.session=s.id"
		}
		if table == "session_titles" {
			title = "COALESCE(t.value,''),COALESCE(t.revision,'')"
			joins += " LEFT JOIN session_titles t ON t.session=s.id"
		}
	}
	query := "SELECT s.id,s.directory,s.model,s.created," + provider + "," + title + " FROM sessions s" + joins
	args := []any{}
	if conversation != "" {
		query += " WHERE s.id=?"
		args = append(args, conversation)
	}
	rows, err := tx.QueryContext(ctx, query+" ORDER BY s.created DESC,s.id", args...)
	if err != nil {
		return result, err
	}
	for rows.Next() {
		var v Session
		if err := rows.Scan(&v.ID, &v.Directory, &v.Model, &v.Created, &v.Provider, &v.Title.Value, &v.Title.Revision); err != nil {
			_ = rows.Close()
			return result, err
		}
		result.Conversations = append(result.Conversations, v)
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil {
		return result, err
	}
	if summary != nil {
		metadata := make(map[string]Session, len(result.Conversations))
		for _, session := range result.Conversations {
			metadata[session.ID] = session
		}
		result.Protocol = RetainedSummaryProtocol
		result.Conversations = []Session{}
		for _, target := range summary.Conversations {
			session, found := metadata[target.ID]
			item := RetainedSummary{Conversation: Session{ID: target.ID}, Error: "target_changed"}
			if found && session.Directory == target.Directory {
				item = summarizeRetained(ctx, tx, session)
			}
			result.Summaries = append(result.Summaries, item)
		}
		return result, tx.Commit()
	}
	if conversation != "" {
		if len(result.Conversations) != 1 {
			return result, sql.ErrNoRows
		}
		rows, err := tx.QueryContext(ctx, "SELECT sequence,run,kind,data FROM records WHERE session=? ORDER BY sequence", conversation)
		if err != nil {
			return result, err
		}
		for rows.Next() {
			var r Record
			if err := rows.Scan(&r.Sequence, &r.RunID, &r.Kind, &r.Data); err != nil {
				_ = rows.Close()
				return result, err
			}
			result.Records = append(result.Records, r)
		}
		err = rows.Err()
		_ = rows.Close()
		if err != nil {
			return result, err
		}
	}
	return result, tx.Commit()
}

func summarizeRetained(ctx context.Context, tx *sql.Tx, session Session) RetainedSummary {
	item := RetainedSummary{Conversation: session}
	rows, err := tx.QueryContext(ctx, "SELECT sequence,run,kind,data FROM records WHERE session=? ORDER BY sequence", session.ID)
	if err != nil {
		item.Error = "history_unavailable"
		return item
	}
	defer func() { _ = rows.Close() }()
	h := sha256.New()
	_, _ = h.Write([]byte("["))
	var high int64
	var latest time.Time
	for rows.Next() {
		var r Record
		if err := rows.Scan(&r.Sequence, &r.RunID, &r.Kind, &r.Data); err != nil {
			item.Error = "history_unavailable"
			return item
		}
		if r.Sequence <= high {
			item.Error = "invalid_history"
			return item
		}
		b, err := json.Marshal(r)
		if err != nil {
			item.Error = "invalid_history"
			return item
		}
		if high > 0 {
			_, _ = h.Write([]byte(","))
		}
		_, _ = h.Write(b)
		high = r.Sequence
		if r.Kind == "run" {
			var run struct {
				Ended string `json:"ended"`
			}
			if json.Unmarshal(r.Data, &run) == nil {
				if ended, err := time.Parse(time.RFC3339Nano, run.Ended); err == nil && ended.After(time.Unix(0, 0)) && ended.After(latest) {
					latest = ended
				}
			}
		}
	}
	if err := rows.Err(); err != nil {
		item.Error = "history_unavailable"
		return item
	}
	_, _ = h.Write([]byte("]"))
	item.Revision = hex.EncodeToString(h.Sum(nil))
	if !latest.IsZero() {
		item.RunEnded = latest.UTC().Format(time.RFC3339Nano)
	}
	return item
}
