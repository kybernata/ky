package harness

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"path/filepath"
	"sort"
)

// ErrorExport contains retained evidence only, never reconstructed wire traffic.
type ErrorExport struct {
	Version int            `json:"version"`
	StoreID string         `json:"store_id"`
	Warning string         `json:"warning"`
	Errors  []ErrorContext `json:"errors"`
}

// ErrorContext includes nearby records and independently located input evidence.
type ErrorContext struct {
	Session Session  `json:"session"`
	Failure Record   `json:"failure"`
	Records []Record `json:"records"`
	Gaps    []string `json:"gaps"`
}

// ExportRecentErrors opens an existing store read-only. It needs neither a live
// owner nor valid provider configuration; missing stores are not created.
func ExportRecentErrors(ctx context.Context, directory, session string, limit, neighbors int) (ErrorExport, error) {
	export := ErrorExport{Version: 1, Warning: "Sensitive local history: prompts, tool arguments/results and provider text may contain secrets. Frame scrubbing is best effort; review before sharing. Not a complete request or wire capture.", Errors: []ErrorContext{}}
	if limit < 1 || neighbors < 0 {
		return export, errors.New("limit must be positive and context must be nonnegative")
	}
	path, err := filepath.Abs(filepath.Join(directory, "history.db"))
	if err != nil {
		return export, err
	}
	u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return export, err
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	if err := db.QueryRowContext(ctx, "SELECT value FROM metadata WHERE key='store_id'").Scan(&export.StoreID); err != nil {
		return export, err
	}
	s := &Store{db: db}
	if session != "" {
		if _, err := s.Session(session); err != nil {
			return export, err
		}
	}
	rows, err := db.QueryContext(ctx, `SELECT session,sequence,run,kind,data FROM records
WHERE (?='' OR session=?) AND (
 (kind IN ('run','provider_response','compaction_error') AND COALESCE(json_extract(data,'$.error'),'') != '')
 OR (kind='tool_outcome' AND json_extract(data,'$.outcome')='error'))
ORDER BY sequence DESC LIMIT ?`, session, session, limit)
	if err != nil {
		return export, err
	}
	type found struct {
		session string
		record  Record
	}
	var failures []found
	for rows.Next() {
		var f found
		if err := rows.Scan(&f.session, &f.record.Sequence, &f.record.RunID, &f.record.Kind, &f.record.Data); err != nil {
			_ = rows.Close()
			return export, err
		}
		failures = append(failures, f)
	}
	err = errors.Join(rows.Err(), rows.Close())
	if err != nil {
		return export, err
	}
	for _, f := range failures {
		metadata, err := s.Session(f.session)
		if err != nil {
			return export, err
		}
		item := ErrorContext{Session: metadata, Failure: f.record, Gaps: []string{"Only neighboring and selected input/attempt records are included; source_through and model_input refer to original retained history."}}
		selected := map[int64]Record{f.record.Sequence: f.record}
		queries := []struct {
			sql  string
			args []any
		}{
			{`SELECT sequence,run,kind,data FROM records WHERE session=? AND sequence<? ORDER BY sequence DESC LIMIT ?`, []any{f.session, f.record.Sequence, neighbors}},
			{`SELECT sequence,run,kind,data FROM records WHERE session=? AND sequence>? ORDER BY sequence LIMIT ?`, []any{f.session, f.record.Sequence, neighbors}},
			{`SELECT sequence,run,kind,data FROM records WHERE session=? AND run=? AND kind='message' AND json_extract(data,'$.role')='user' AND sequence<=? ORDER BY sequence DESC LIMIT 1`, []any{f.session, f.record.RunID, f.record.Sequence}},
		}
		// Neighbors alone often miss the prompt and prepared input, especially
		// after a large tool batch. Never select later evidence as its cause.
		for _, kind := range []string{"run_start", "prompt", "model_input", "provider_request", "provider_response", "message", "tool_start", "tool_outcome"} {
			queries = append(queries, struct {
				sql  string
				args []any
			}{
				`SELECT sequence,run,kind,data FROM records WHERE session=? AND run=? AND kind=? AND sequence<=? ORDER BY sequence DESC LIMIT 1`,
				[]any{f.session, f.record.RunID, kind, f.record.Sequence},
			})
		}
		for _, q := range queries {
			r, err := db.QueryContext(ctx, q.sql, q.args...)
			if err != nil {
				return export, err
			}
			for r.Next() {
				var record Record
				if err := r.Scan(&record.Sequence, &record.RunID, &record.Kind, &record.Data); err != nil {
					_ = r.Close()
					return export, err
				}
				selected[record.Sequence] = record
			}
			err = errors.Join(r.Err(), r.Close())
			if err != nil {
				return export, err
			}
		}
		captured := false
		for _, record := range selected {
			item.Records = append(item.Records, record)
			if record.Kind == "provider_response" && record.RunID == f.record.RunID && record.Sequence <= f.record.Sequence {
				var d ProviderDiagnostic
				if json.Unmarshal(record.Data, &d) == nil && d.Error != "" {
					captured = true
				}
			}
		}
		if !captured {
			item.Gaps = append(item.Gaps, "No failed provider-attempt capture found for this error; older history cannot recover missing stream frames, and this error may not be provider-related.")
		}
		sort.Slice(item.Records, func(i, j int) bool { return item.Records[i].Sequence < item.Records[j].Sequence })
		export.Errors = append(export.Errors, item)
	}
	return export, nil
}
