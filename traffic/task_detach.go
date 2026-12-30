package traffic

// task_detach.go — chunked deletion of the traffic a deleted task recorded.
//
// Task deletion used to stage the traffic removal inside the PostgreSQL delete
// transaction (StageDeleteHostsExact): it held wmu and the PG table locks while
// it ran one big DELETE over every exchange of every host the task owned. On a
// capture-heavy index (millions of rows, trigram FTS) that can take from many
// minutes to hours, and every other task deletion piled up behind the locks
// ("409 task is being deleted"). DetachTaskTraffic removes the same rows in
// small committed chunks in the background and holds wmu only per chunk, so the
// PG transaction and the HTTP request are never held hostage by SQLite.
//
// Semantics: only exchanges whose task_id equals the deleted task's id are
// removed. Panel-captured / pre-column exchanges (task_id='') and other tasks'
// rows are left alone even when they share a host, which is exactly the set a
// task deletion can prove it owns.

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// detachChunkRows bounds one committed chunk of a background task-traffic
// delete. Small enough that record() is never stalled long (wmu is released
// between chunks), large enough that the per-chunk overhead is negligible.
const detachChunkRows = 5000

// detachChunkPause yields to a waiting recorder between two chunks.
const detachChunkPause = 5 * time.Millisecond

// ftsDefaultAutomerge is the FTS5 default automerge setting; detach leaves it
// restored so normal recording behaves as before.
const ftsDefaultAutomerge = 4

// setFTSAutomerge changes the contentless full-text index's automerge setting
// (0 disables automatic segment merging). The setting is stored in ex_fts_config
// and therefore persists until changed again; DetachTaskTraffic restores the
// default at the end and initIndex resets it on startup in case a sweep was
// interrupted.
func (t *Traffic) setFTSAutomerge(value int) {
	if t == nil || !t.fts {
		return
	}
	t.wmu.Lock()
	_, err := t.db.Exec(`INSERT INTO ex_fts(ex_fts, rank) VALUES('automerge', ?)`, value)
	t.wmu.Unlock()
	if err != nil {
		slog.Warn("[traffic] failed to set full-text automerge", "value", value, "err", err)
	}
}

// CountTaskTraffic returns how many recorded exchanges belong to the task id.
// Cheap (idx_ex_task_ts). Used for the synchronous "traffic_deleted" number in
// the delete response before the background sweep starts.
func (t *Traffic) CountTaskTraffic(taskID string) (int64, error) {
	if t == nil || strings.TrimSpace(taskID) == "" {
		return 0, nil
	}
	var n int64
	err := t.db.QueryRow(`SELECT COUNT(*) FROM exchanges WHERE task_id=?`, taskID).Scan(&n)
	return n, err
}

// DetachTaskTraffic removes every exchange recorded by taskID and returns the
// number of exchange rows it deleted. The work happens in detachChunkRows
// committed chunks, each under wmu, so the recorder and other traffic writers
// keep running between chunks. Blobs are garbage-collected once at the end and
// the index space is handed to the existing background reclamation.
//
// exclusiveHosts, when non-nil, are the hosts that belonged only to this task
// at delete time (resolved inside the PostgreSQL delete transaction). Rows on
// those hosts that carry no task id (panel/legacy captures) are swept too, so
// older traffic that predates the task_id column is still cleaned up.
//
// Idempotent: a second call after the rows are gone returns 0. Any error stops
// the sweep; rows already removed stay removed (the task itself is already
// deleted in PostgreSQL, so partial traffic cleanup is harmless).
func (t *Traffic) DetachTaskTraffic(taskID string, exclusiveHosts []string) (int64, error) {
	if t == nil || strings.TrimSpace(taskID) == "" {
		return 0, nil
	}
	// FTS5 automerge (default 4) merges segments on every delete commit; on a
	// large index that makes one 5000-row chunk take tens of seconds (observed
	// 37s/commit). While the bulk sweep runs, automerge is switched off so a
	// commit is ~0.05s; it is restored afterwards and the existing bounded
	// reclamation merges the tombstones in the background.
	t.setFTSAutomerge(0)
	defer t.setFTSAutomerge(ftsDefaultAutomerge)
	var total int64
	byTask := func(limit int) (int64, error) {
		return t.detachChunk(`task_id=?`, limit, taskID)
	}
	for {
		if t.stopping() {
			slog.Info("[traffic] task traffic detach interrupted by shutdown", "task_id", taskID, "deleted", total)
			return total, nil
		}
		n, err := byTask(detachChunkRows)
		if err != nil {
			return total, err
		}
		total += n
		if n < detachChunkRows {
			break
		}
		time.Sleep(detachChunkPause)
	}
	// Legacy / panel rows without a task id on hosts that belonged only to this task.
	if len(exclusiveHosts) > 0 {
		for {
			if t.stopping() {
				return total, nil
			}
			n, err := t.detachChunk(`host IN (SELECT value FROM json_each(?)) AND (task_id=? OR task_id='')`, detachChunkRows, jsonHosts(exclusiveHosts), taskID)
			if err != nil {
				return total, err
			}
			total += n
			if n < detachChunkRows {
				break
			}
			time.Sleep(detachChunkPause)
		}
	}
	if total > 0 {
		t.wmu.Lock()
		t.clearSignalCache()
		_ = t.gcBlobs()
		t.wmu.Unlock()
		t.reclaim()
	}
	t.sweepEmptyHostTrees()
	return total, nil
}

// jsonHosts renders hosts as a JSON array for json_each(?).
func jsonHosts(hosts []string) string {
	clean := make([]string, 0, len(hosts))
	seen := map[string]bool{}
	for _, h := range hosts {
		h = strings.ToLower(strings.TrimSpace(h))
		if h == "" || seen[h] {
			continue
		}
		seen[h] = true
		clean = append(clean, h)
	}
	b, _ := json.Marshal(clean)
	return string(b)
}

// detachChunk removes at most limit exchanges matching cond (with args) in one
// committed transaction. Returns how many exchange rows it deleted.
func (t *Traffic) detachChunk(cond string, limit int, args ...any) (int64, error) {
	t.wmu.Lock()
	defer t.wmu.Unlock()

	qargs := append(append([]any{}, args...), limit)
	rows, err := t.db.Query(`SELECT rowid, id FROM exchanges WHERE `+cond+` ORDER BY rowid LIMIT ?`, qargs...)
	if err != nil {
		return 0, err
	}
	var rowids []int64
	var ids []string
	for rows.Next() {
		var rowid int64
		var id string
		if err := rows.Scan(&rowid, &id); err != nil {
			rows.Close()
			return 0, err
		}
		rowids = append(rowids, rowid)
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if len(rowids) == 0 {
		return 0, nil
	}

	qRow, argsRow := inClause(rowids)
	qID, argsID := inClause(ids)

	tx, err := t.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback() //nolint:errcheck // no-op once committed

	if t.fts {
		if _, err := tx.Exec(`DELETE FROM ex_fts WHERE rowid IN (`+qRow+`)`, argsRow...); err != nil {
			return 0, fmt.Errorf("delete full-text index: %w", err)
		}
	}
	if _, err := tx.Exec(`DELETE FROM exchange_bodies WHERE id IN (`+qID+`)`, argsID...); err != nil {
		return 0, fmt.Errorf("delete bodies: %w", err)
	}
	if _, err := tx.Exec(`DELETE FROM stream_messages WHERE exchange_id IN (`+qID+`)`, argsID...); err != nil {
		return 0, fmt.Errorf("delete stream messages: %w", err)
	}
	if _, err := tx.Exec(`DELETE FROM exchange_rewrites WHERE exchange_id IN (`+qID+`)`, argsID...); err != nil {
		return 0, fmt.Errorf("delete rewrite trace: %w", err)
	}
	if _, err := tx.Exec(`DELETE FROM blob_refs WHERE exchange_id IN (`+qID+`)`, argsID...); err != nil {
		return 0, fmt.Errorf("delete blob references: %w", err)
	}
	res, err := tx.Exec(`DELETE FROM exchanges WHERE rowid IN (`+qRow+`)`, argsRow...)
	if err != nil {
		return 0, fmt.Errorf("delete index rows: %w", err)
	}
	n, _ := res.RowsAffected()
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit task traffic deletion: %w", err)
	}
	t.clearSignalCache()
	return n, nil
}

// DetachTaskTrafficAsync runs DetachTaskTraffic on the reaping wait group so a
// shutdown/Close waits for an in-flight sweep instead of closing the database
// under it.
func (t *Traffic) DetachTaskTrafficAsync(taskID string, exclusiveHosts []string, done func(deleted int64, err error)) {
	if t == nil {
		if done != nil {
			done(0, nil)
		}
		return
	}
	t.reaping.Go(func() {
		n, err := t.DetachTaskTraffic(taskID, exclusiveHosts)
		if done != nil {
			done(n, err)
		}
	})
}

// sweepEmptyHostTrees removes legacy on-disk host directories (pre-SQLite
// exchanges) whose host no longer has any index row. Best-effort; runs after
// the rows are gone so a host shared with another task keeps its tree.
func (t *Traffic) sweepEmptyHostTrees() {
	entries, err := os.ReadDir(t.dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), "_") {
			continue
		}
		host := strings.ToLower(e.Name())
		var n int
		if err := t.db.QueryRow(`SELECT COUNT(*) FROM exchanges WHERE host=?`, host).Scan(&n); err != nil || n > 0 {
			continue
		}
		_ = os.RemoveAll(filepath.Join(t.dir, e.Name()))
	}
}

// inClause renders "?,?,..." and its argument list for a SQLite IN () list.
func inClause[T any](vals []T) (string, []any) {
	var b strings.Builder
	args := make([]any, len(vals))
	for i, v := range vals {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteByte('?')
		args[i] = v
	}
	return b.String(), args
}

var (
	_ = sql.ErrNoRows
	_ = errors.New
)
