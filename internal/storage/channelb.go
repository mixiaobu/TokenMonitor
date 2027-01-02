// channelb.go — channel B storage (contract
// docs/PHASE3.5-CONTRACT.md §四): the request-detail channel that drives
// request_log + request_content and NEVER the aggregate tables.
//
// Idempotency model: the collector re-delivers terminal requests after
// restarts; UpsertRequestLog degrades every re-delivery to a same-value
// rewrite (guarded upsert — nullable fields never lose a stored value, the
// terminal status never downgrades), so replaying the same window any number
// of times is a no-op. Only terminal rows are stored; queued/generating rows
// are in-progress and belong to the live view, not history.
package storage

import (
	"database/sql"
	"fmt"
	"strings"
)

// RequestContentRow is one request's text payload (contract §2.4/§四): the
// side table that keeps bulky text out of request_log so aggregation,
// retention and backup stay lean. ID is the SAME composite id as the
// request_log row it belongs to (<instance_id>:<request-id>).
type RequestContentRow struct {
	ID            string
	Model         string
	OutputText    string
	ReasoningText string
	ToolCallsJSON string
	CreatedAt     int64 // unix ms; 0 stores NULL (unknown)
}

// terminalStatus reports whether a request status is terminal (the engine's
// non-terminal states queued/generating are never stored; everything else —
// completed/interrupted/failed — is a finished request). Unknown future
// statuses are treated as terminal: losing detail is worse than storing it.
func terminalStatus(status string) bool {
	return status != "queued" && status != "generating"
}

// compositeRequestID builds the channel-B primary key: <instance_id>:<id>.
// Ids that already carry the instance prefix (the collector prefixes them)
// are returned unchanged — the operation is idempotent either way.
func compositeRequestID(instanceID, id string) string {
	if instanceID == "" {
		return id
	}
	if strings.HasPrefix(id, instanceID+":") {
		return id
	}
	return instanceID + ":" + id
}

// UpsertRequestLog stores (or refreshes) terminal request_log rows in one
// transaction and returns the number of rows stored (non-terminal rows are
// skipped, not counted). This is channel B's canonical write (contract §四):
//
//   - Primary key = <instance_id>:<request-id> composite (RequestLogRow.ID
//     is prefixed automatically when it does not already carry it), so two
//     engine instances can never collide on a bare uuid.
//   - Idempotent: re-delivering the same terminal row rewrites the same
//     values. Guarded columns — nullable fields (ended_at, prefill_tokens,
//     decode_tok_s, finish_reason, ttft_ms) never overwrite a stored value
//     with NULL, and status never downgrades (completed > interrupted >
//     failed); scalar columns are last-write-wins, which for identical
//     re-deliveries is a same-value rewrite.
//
// Channel B NEVER touches daily_usage/usage_hourly (contract §一) — the
// v2 CommitRequests/RefreshDailyUsage path stays for mock.db only.
func (d *DB) UpsertRequestLog(rows []RequestLogRow) (int64, error) {
	if len(rows) == 0 {
		return 0, nil
	}
	tx, err := d.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback() //nolint:errcheck // rollback after commit is a no-op

	stmt, err := tx.Prepare(`INSERT INTO request_log
		(id, engine_instance_id, model, started_at, ended_at, status,
		 input_tokens, output_tokens, cached_tokens, prefill_tokens, total_tokens,
		 duration_ms, decode_tok_s, finish_reason, ttft_ms)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET
			engine_instance_id = excluded.engine_instance_id,
			model = CASE WHEN excluded.model != '' THEN excluded.model ELSE request_log.model END,
			started_at = excluded.started_at,
			ended_at = COALESCE(excluded.ended_at, request_log.ended_at),
			status = CASE
				WHEN request_log.status = 'completed' THEN 'completed'
				WHEN excluded.status = 'completed' THEN 'completed'
				WHEN request_log.status = 'interrupted' THEN 'interrupted'
				WHEN excluded.status = 'interrupted' THEN 'interrupted'
				ELSE excluded.status
			END,
			input_tokens = excluded.input_tokens,
			output_tokens = excluded.output_tokens,
			cached_tokens = excluded.cached_tokens,
			prefill_tokens = COALESCE(excluded.prefill_tokens, request_log.prefill_tokens),
			total_tokens = excluded.total_tokens,
			duration_ms = excluded.duration_ms,
			decode_tok_s = COALESCE(excluded.decode_tok_s, request_log.decode_tok_s),
			finish_reason = COALESCE(excluded.finish_reason, request_log.finish_reason),
			ttft_ms = COALESCE(excluded.ttft_ms, request_log.ttft_ms)`)
	if err != nil {
		return 0, err
	}
	defer stmt.Close()

	var stored int64
	for _, r := range rows {
		if !terminalStatus(r.Status) {
			continue // in-progress rows are not history (contract §四)
		}
		id := compositeRequestID(r.EngineInstanceID, r.ID)
		if _, err := stmt.Exec(id, r.EngineInstanceID, r.Model, r.StartedAt, r.EndedAt, r.Status,
			r.InputTokens, r.OutputTokens, r.CachedTokens, r.PrefillTokens, r.TotalTokens,
			r.DurationMs, r.DecodeTokS, r.FinishReason, r.TTFTMs); err != nil {
			return stored, fmt.Errorf("upsert request %s: %w", id, err)
		}
		stored++
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return stored, nil
}

// UpsertRequestContent stores (or enriches) one request's text payload
// (contract §2.4). COALESCE guard: an empty/NULL incoming field NEVER
// overwrites a stored non-empty value — late-arriving content fills gaps,
// re-deliveries degrade to same-value rewrites, and a partial re-delivery
// cannot erase what an earlier poll already captured.
func (d *DB) UpsertRequestContent(row RequestContentRow) error {
	if row.ID == "" {
		return fmt.Errorf("request_content 缺少 id")
	}
	var createdAt any
	if row.CreatedAt > 0 {
		createdAt = row.CreatedAt
	}
	// 0 → SQL NULL: an unknown created_at must not masquerade as a value
	// (the COALESCE guard below keeps the stored one).
	_, err := d.db.Exec(`INSERT INTO request_content
		(id, model, output_text, reasoning_text, tool_calls_json, created_at)
		VALUES (?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET
			model = COALESCE(NULLIF(excluded.model, ''), request_content.model),
			output_text = COALESCE(NULLIF(excluded.output_text, ''), request_content.output_text),
			reasoning_text = COALESCE(NULLIF(excluded.reasoning_text, ''), request_content.reasoning_text),
			tool_calls_json = COALESCE(NULLIF(excluded.tool_calls_json, ''), request_content.tool_calls_json),
			created_at = COALESCE(excluded.created_at, request_content.created_at)`,
		row.ID, nullIfEmpty(row.Model), nullIfEmpty(row.OutputText),
		nullIfEmpty(row.ReasoningText), nullIfEmpty(row.ToolCallsJSON), createdAt)
	if err != nil {
		return fmt.Errorf("upsert request_content %s: %w", row.ID, err)
	}
	return nil
}

// GetRequestContent reads one content row; sql.ErrNoRows when the request
// has no stored content.
func (d *DB) GetRequestContent(id string) (RequestContentRow, error) {
	var r RequestContentRow
	var model, out, reasoning, tools sql.NullString
	var createdAt sql.NullInt64
	// 纯读走读池(WAL 快照);UpsertRequestContent 为自动提交,读取方各自
	// 开启新读事务,总能看到最近已提交的内容行(无事务内 read-your-writes 依赖)。
	err := d.rd.QueryRow(`SELECT id, model, output_text, reasoning_text, tool_calls_json, created_at
		FROM request_content WHERE id = ?`, id).
		Scan(&r.ID, &model, &out, &reasoning, &tools, &createdAt)
	r.Model = model.String
	r.OutputText = out.String
	r.ReasoningText = reasoning.String
	r.ToolCallsJSON = tools.String
	r.CreatedAt = createdAt.Int64
	return r, err
}

// nullIfEmpty maps "" to nil so the COALESCE(NULLIF(...)) guard treats an
// unset string as "unknown" rather than "explicitly empty".
func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}
