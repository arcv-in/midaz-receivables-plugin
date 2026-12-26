// Package pgutil has what the repositories share: lists, updates of one row, and values that may be empty.
package pgutil

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// Row is a *sql.Row or a *sql.Rows.
type Row interface{ Scan(dest ...any) error }

// List reads every row. what names them in the errors. Without any, the result is an empty list, never nil.
func List[T any](ctx context.Context, db *sql.DB, what string, scan func(Row) (T, error), query string, args ...any) ([]T, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("repository: failed to query %s: %w", what, err)
	}
	defer rows.Close()

	out := []T{}

	for rows.Next() {
		item, err := scan(rows)
		if err != nil {
			return nil, fmt.Errorf("repository: failed to read %s: %w", what, err)
		}

		out = append(out, item)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("repository: failed to read %s: %w", what, err)
	}

	return out, nil
}

// UpdateOne runs an update of the row with an id, and returns missing when there is none.
func UpdateOne(ctx context.Context, db *sql.DB, what string, missing error, query string, args ...any) error {
	result, err := db.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("repository: failed to update %s: %w", what, err)
	}

	changed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("repository: failed to update %s: %w", what, err)
	}

	if changed == 0 {
		return missing
	}

	return nil
}

// Optional is NULL when the value is empty.
func Optional(value string) sql.NullString {
	return sql.NullString{String: value, Valid: value != ""}
}

// Day is the date of a moment, or NULL when there is none.
func Day(at *time.Time) sql.NullString {
	if at == nil {
		return sql.NullString{}
	}

	return Optional(at.Format(time.DateOnly))
}
