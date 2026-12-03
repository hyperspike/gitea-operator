/*
Copyright 2026 Dan Molik.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package backup

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"iter"
	"log/slog"
	"strings"
)

// SplitSQL yields the statements of an SQL dump written by xorm's
// DumpTables, without their terminating semicolons. It splits on semicolons
// outside single-quoted strings and drops -- and /* */ comments outside them.
// xorm writes every value as a single-quoted string with quotes doubled, an
// e'\xNN' segment for control characters, or '\x..' for bytea, so tracking
// single quotes is enough to find where statements end.
//
// Unlike xorm's own Import, a statement can be any size: a large row isn't
// cut off, and read errors (including a part failing its checksum) end the
// sequence with that error rather than silently stopping.
func SplitSQL(r io.Reader) iter.Seq2[string, error] {
	return func(yield func(string, error) bool) {
		br := bufio.NewReaderSize(r, 1<<16)
		var stmt bytes.Buffer
		inQuote := false
		emit := func() bool {
			s := strings.TrimSpace(stmt.String())
			stmt.Reset()
			if s == "" {
				return true
			}
			return yield(s, nil)
		}
		for {
			b, err := br.ReadByte()
			if errors.Is(err, io.EOF) {
				if inQuote {
					yield("", fmt.Errorf("the SQL dump ends inside a string"))
					return
				}
				emit()
				return
			}
			if err != nil {
				yield("", err)
				return
			}
			if inQuote {
				stmt.WriteByte(b)
				if b == '\'' {
					inQuote = false
				}
				continue
			}
			switch b {
			case '\'':
				inQuote = true
				stmt.WriteByte(b)
			case ';':
				if !emit() {
					return
				}
			case '-', '/':
				next, err := br.Peek(1)
				switch {
				case err == nil && b == '-' && next[0] == '-':
					if _, err := br.ReadString('\n'); err != nil && !errors.Is(err, io.EOF) {
						yield("", err)
						return
					}
				case err == nil && b == '/' && next[0] == '*':
					if err := skipBlockComment(br); err != nil {
						yield("", err)
						return
					}
				default:
					stmt.WriteByte(b)
				}
			default:
				stmt.WriteByte(b)
			}
		}
	}
}

func skipBlockComment(br *bufio.Reader) error {
	if _, err := br.ReadByte(); err != nil { // the '*' of "/*"
		return err
	}
	star := false
	for {
		b, err := br.ReadByte()
		if errors.Is(err, io.EOF) {
			return fmt.Errorf("the SQL dump ends inside a comment")
		}
		if err != nil {
			return err
		}
		if star && b == '/' {
			return nil
		}
		star = b == '*'
	}
}

// SequencesQuery lists the Postgres serial sequences of the current schema's
// tables, as table, column and sequence. RestoreDatabase passes each row to
// SetvalSQL after loading a dump.
const SequencesQuery = `SELECT quote_ident(c.table_name) AS tbl, quote_ident(c.column_name) AS col,
	pg_get_serial_sequence(quote_ident(c.table_schema) || '.' || quote_ident(c.table_name), c.column_name) AS seq
	FROM information_schema.columns c
	WHERE c.table_schema = current_schema() AND c.column_default LIKE 'nextval(%'`

// SetvalSQL moves a sequence past the largest value of its column. tbl and
// col come quoted from SequencesQuery; seq is passed as a string literal.
func SetvalSQL(tbl, col, seq string) string {
	return fmt.Sprintf("SELECT setval('%s', COALESCE((SELECT MAX(%s) FROM %s), 0) + 1, false)",
		strings.ReplaceAll(seq, "'", "''"), col, tbl)
}

// ExecSQL runs statements on db in one transaction and, on Postgres, then
// resets every serial sequence past the restored rows. It goes to
// database/sql directly: the forge's ORM rewrites ? and backticks in the SQL
// it runs, which would change the values in the dump's string literals.
func ExecSQL(ctx context.Context, db *sql.DB, postgres bool, statements iter.Seq2[string, error]) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	rollback := func(err error) error { return errors.Join(err, tx.Rollback()) }
	n := 0
	for stmt, err := range statements {
		if err != nil {
			return rollback(err)
		}
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return rollback(fmt.Errorf("statement %d (%.120s): %w", n+1, stmt, err))
		}
		n++
	}
	if postgres {
		if err := resetSequences(ctx, tx); err != nil {
			return rollback(fmt.Errorf("reset sequences: %w", err))
		}
	}
	slog.Info("restored the database", slog.Int("statements", n))
	return tx.Commit()
}

func resetSequences(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, SequencesQuery)
	if err != nil {
		return err
	}
	var sets []string
	for rows.Next() {
		var tbl, col string
		var seq sql.NullString
		if err := rows.Scan(&tbl, &col, &seq); err != nil {
			_ = rows.Close()
			return err
		}
		if seq.Valid {
			sets = append(sets, SetvalSQL(tbl, col, seq.String))
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, s := range sets {
		if _, err := tx.ExecContext(ctx, s); err != nil {
			return err
		}
	}
	return nil
}
