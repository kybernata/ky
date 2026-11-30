package harness

import (
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"unicode/utf8"
)

// HistoryPage is original JSON text, with a cursor even within a large record.
// Reassemble data_fragment values at their byte offsets to recover original data.
type HistoryPage struct {
	Sequence     int64  `json:"sequence,omitempty"`
	RunID        string `json:"run_id,omitempty"`
	Kind         string `json:"kind,omitempty"`
	DataFragment string `json:"data_fragment,omitempty"`
	Offset       int    `json:"offset"`
	NextSequence int64  `json:"next_sequence"`
	NextOffset   int    `json:"next_offset"`
	Done         bool   `json:"done"`
}

// HistoryPage reads one record in a conversation, never interpreting its content.
// Limit bounds this response, not the accessible history or conversation length.
func (s *Store) HistoryPage(id string, sequence int64, offset, limit int) (HistoryPage, error) {
	if sequence < 0 || sequence == math.MaxInt64 || offset < 0 || limit < 1 || limit > 65536 {
		return HistoryPage{}, errors.New("history requires sequence >= 0, offset >= 0 and page limit 1..65536 bytes")
	}
	var r Record
	err := s.db.QueryRow("SELECT sequence,run,kind,data FROM records WHERE session=? AND sequence>=? ORDER BY sequence LIMIT 1", id, sequence).Scan(&r.Sequence, &r.RunID, &r.Kind, &r.Data)
	if errors.Is(err, sql.ErrNoRows) && offset == 0 {
		return HistoryPage{Done: true, NextSequence: sequence}, nil
	}
	if err != nil {
		return HistoryPage{}, err
	}
	if offset > len(r.Data) || (offset != 0 && r.Sequence != sequence) || (offset < len(r.Data) && !utf8.RuneStart(r.Data[offset])) {
		return HistoryPage{}, errors.New("invalid history offset; use the returned next_sequence and next_offset cursor")
	}
	end := offset + min(limit, len(r.Data)-offset)
	for end < len(r.Data) && !utf8.RuneStart(r.Data[end]) {
		end++ // A page can exceed limit by up to three bytes to finish a rune.
	}
	p := HistoryPage{Sequence: r.Sequence, RunID: r.RunID, Kind: r.Kind, DataFragment: string(r.Data[offset:end]), Offset: offset, NextSequence: r.Sequence, NextOffset: end}
	if end == len(r.Data) {
		p.NextSequence, p.NextOffset = r.Sequence+1, 0
	}
	return p, nil
}

func (e *Engine) readHistory(arguments string) (string, error) {
	args := struct {
		Sequence int64 `json:"sequence"`
		Offset   int   `json:"offset"`
		Limit    int   `json:"limit"`
	}{Limit: 8192}
	decoder := json.NewDecoder(strings.NewReader(arguments))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&args); err != nil {
		return "", err
	}
	// Require one object, like the other model tools. Null is not an object.
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(arguments), &fields) != nil || fields == nil {
		return "", ErrInvalid
	}
	for _, value := range fields {
		if string(value) == "null" {
			return "", ErrInvalid
		}
	}
	page, err := e.Store.HistoryPage(e.Session.ID, args.Sequence, args.Offset, args.Limit)
	if err != nil {
		return "", err
	}
	return string(mustJSON(page)), nil
}
