package session

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"

	externaljournal "denova/internal/agents/runtime/external/journal"
)

func backupSessionDBFile(dbPath string, fromVersion int) error {
	backupPath := fmt.Sprintf("%s.v%d.bak", dbPath, fromVersion)
	if _, err := os.Stat(backupPath); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	src, err := os.Open(dbPath)
	if err != nil {
		return err
	}
	defer src.Close()
	tmpPath := backupPath + ".tmp"
	dst, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(dst, src)
	syncErr := dst.Sync()
	closeErr := dst.Close()
	if err := errors.Join(copyErr, syncErr, closeErr); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, backupPath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

func ensureColumnTx(ctx context.Context, conn *sql.Conn, table, column, columnDef string) error {
	exists := false
	if err := eachRow(ctx, conn, fmt.Sprintf(`PRAGMA table_info(%s)`, table), nil, func(rows *sql.Rows) error {
		var cid int
		var name, typ string
		var notNull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
			return err
		}
		if name == column {
			exists = true
		}
		return nil
	}); err != nil {
		return err
	}
	if exists {
		return nil
	}
	_, err := conn.ExecContext(ctx, fmt.Sprintf(`ALTER TABLE %s ADD COLUMN %s %s`, table, column, columnDef))
	return err
}

// migrateSessionDB performs an idempotent, backed-up forward schema migration
// (v1/v2 -> v3) adding external index tables and deferred recovery metadata.
func migrateSessionDB(ctx context.Context, writer *sql.DB, dbPath string, fromVersion int) error {
	if _, err := writer.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		slog.WarnContext(ctx, "[agents/session] checkpoint sqlite WAL before schema migration failed", "path", dbPath, "error", err)
	}
	if err := backupSessionDBFile(dbPath, fromVersion); err != nil {
		return fmt.Errorf("backup session sqlite before v%d->v%d migration: %w", fromVersion, sessionSchemaUserVer, err)
	}
	conn, err := writer.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire sqlite connection for schema migration: %w", err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		return fmt.Errorf("begin sqlite schema migration: %w", err)
	}
	rollback := func(cause error) error {
		_, _ = conn.ExecContext(context.Background(), `ROLLBACK`)
		return cause
	}
	if err := ensureColumnTx(ctx, conn, "sessions", "last_context_seq", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return rollback(fmt.Errorf("add sessions.last_context_seq: %w", err))
	}
	if err := ensureColumnTx(ctx, conn, "sessions", "external_checkpoint_seq", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return rollback(fmt.Errorf("add sessions.external_checkpoint_seq: %w", err))
	}
	if err := ensureColumnTx(ctx, conn, "agent_sessions", "recovery_revision", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return rollback(fmt.Errorf("add agent_sessions.recovery_revision: %w", err))
	}
	if _, err := conn.ExecContext(ctx, sessionSchemaSQL); err != nil {
		return rollback(fmt.Errorf("apply session sqlite v%d schema: %w", sessionSchemaUserVer, err))
	}
	if _, err := conn.ExecContext(ctx, `UPDATE agent_sessions SET recovery_revision = revision WHERE recovery_json != '' AND recovery_revision = 0`); err != nil {
		return rollback(fmt.Errorf("backfill agent_sessions.recovery_revision: %w", err))
	}
	if _, err := conn.ExecContext(ctx, `UPDATE sessions SET last_context_seq = COALESCE((SELECT MAX(seq) FROM session_entries e WHERE e.session_id = sessions.id AND (e.is_canonical = 1 OR e.kind = 'clear' OR (e.kind = 'external' AND e.role IN (?, ?)))), 0)`,
		string(externaljournal.ToolFinished), string(externaljournal.ContextCheckpoint)); err != nil {
		return rollback(fmt.Errorf("backfill sessions.last_context_seq: %w", err))
	}
	if _, err := conn.ExecContext(ctx, `DELETE FROM external_operation_tools`); err != nil {
		return rollback(fmt.Errorf("reset external_operation_tools for backfill: %w", err))
	}
	if _, err := conn.ExecContext(ctx, `DELETE FROM external_operations`); err != nil {
		return rollback(fmt.Errorf("reset external_operations for backfill: %w", err))
	}
	sessionIDs, err := queryStrings(ctx, conn, `SELECT DISTINCT session_id FROM session_entries WHERE kind = 'external' ORDER BY session_id ASC`)
	if err != nil {
		return rollback(fmt.Errorf("list external sessions for backfill: %w", err))
	}
	for _, sessionID := range sessionIDs {
		var checkpointSeq int64
		if err := eachRow(ctx, conn, `SELECT seq, payload_json FROM session_entries WHERE session_id = ? AND kind = 'external' ORDER BY seq ASC`, []any{sessionID}, func(rows *sql.Rows) error {
			var seq int64
			var payload string
			if err := rows.Scan(&seq, &payload); err != nil {
				return err
			}
			rec, err := decodeJSONString[externaljournal.Record](payload)
			if err != nil {
				return fmt.Errorf("decode external record seq=%d during migration: %w", seq, err)
			}
			ckpt, err := applyExternalIndexTx(ctx, conn, sessionID, seq, rec)
			if err != nil {
				return err
			}
			if ckpt > checkpointSeq {
				checkpointSeq = ckpt
			}
			return nil
		}); err != nil {
			return rollback(err)
		}
		if checkpointSeq > 0 {
			if _, err := conn.ExecContext(ctx, `UPDATE sessions SET external_checkpoint_seq = ? WHERE id = ?`, checkpointSeq, sessionID); err != nil {
				return rollback(fmt.Errorf("backfill sessions.external_checkpoint_seq: %w", err))
			}
		}
	}
	if _, err := conn.ExecContext(ctx, fmt.Sprintf(`PRAGMA user_version = %d`, sessionSchemaUserVer)); err != nil {
		return rollback(fmt.Errorf("update session sqlite user_version: %w", err))
	}
	if _, err := conn.ExecContext(ctx, `COMMIT`); err != nil {
		return rollback(fmt.Errorf("commit sqlite schema migration: %w", err))
	}
	slog.InfoContext(ctx, "[agents/session] migrated session sqlite schema", "path", dbPath, "from_version", fromVersion, "to_version", sessionSchemaUserVer, "external_sessions", len(sessionIDs))
	return nil
}
