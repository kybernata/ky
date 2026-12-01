package harness

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"path/filepath"
)

// RetainedSnapshot contains saved evidence, never an execution or a control handle.
type RetainedSnapshot struct {
	Protocol      string    `json:"protocol"`
	Store         string    `json:"store_id"`
	Conversations []Session `json:"conversations"`
	Records       []Record  `json:"records,omitempty"`
}

// ReadRetained opens only an existing database, without schema changes, owner
// locks, recovery, configuration, providers or tools. One transaction qualifies
// the store identity and all returned evidence together, including during resume.
func ReadRetained(ctx context.Context, directory, conversation string) (RetainedSnapshot, error) {
	result := RetainedSnapshot{Protocol: "ky-retained-v1", Conversations: []Session{}}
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
