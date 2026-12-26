package pgutil

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	errDown    = errors.New("connection refused")
	errMissing = errors.New("missing")
)

// TestList tests that no rows are an empty list, and that no failure of the reading is lost.
func TestList(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)

	names := func() ([]string, error) {
		return List(context.Background(), db, "names", func(row Row) (name string, err error) {
			return name, row.Scan(&name)
		}, "SELECT name FROM people WHERE age > $1", 18)
	}
	rows := func() *sqlmock.Rows { return sqlmock.NewRows([]string{"name"}) }

	mock.ExpectQuery("SELECT name FROM people").WithArgs(18).WillReturnRows(rows().AddRow("Ana").AddRow("Caio"))

	list, err := names()
	require.NoError(t, err)
	assert.Equal(t, []string{"Ana", "Caio"}, list)

	mock.ExpectQuery("SELECT").WillReturnRows(rows())

	list, err = names()
	require.NoError(t, err)
	assert.Equal(t, []string{}, list)

	mock.ExpectQuery("SELECT").WillReturnError(errDown)

	_, err = names()
	require.ErrorIs(t, err, errDown)

	mock.ExpectQuery("SELECT").WillReturnRows(rows().AddRow(nil))

	_, err = names()
	require.ErrorContains(t, err, "failed to read names")

	mock.ExpectQuery("SELECT").WillReturnRows(rows().AddRow("Ana").AddRow("Caio").RowError(1, errDown))

	_, err = names()
	require.ErrorIs(t, err, errDown)
}

// TestUpdateOne tests that an update of nothing is an error.
func TestUpdateOne(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)

	update := func() error {
		return UpdateOne(context.Background(), db, "name", errMissing, "UPDATE people SET name = $2 WHERE id = $1", 1, "Ana")
	}

	mock.ExpectExec("UPDATE people").WithArgs(1, "Ana").WillReturnResult(sqlmock.NewResult(0, 1))
	require.NoError(t, update())

	mock.ExpectExec("UPDATE people").WillReturnResult(sqlmock.NewResult(0, 0))
	require.ErrorIs(t, update(), errMissing)

	mock.ExpectExec("UPDATE people").WillReturnError(errDown)
	require.ErrorIs(t, update(), errDown)

	mock.ExpectExec("UPDATE people").WillReturnResult(sqlmock.NewErrorResult(errDown))
	require.ErrorIs(t, update(), errDown)
}

// TestOptional tests that nothing is stored as NULL.
func TestOptional(t *testing.T) {
	day := time.Date(2026, 12, 26, 23, 0, 0, 0, time.UTC)

	assert.Equal(t, sql.NullString{}, Optional(""))
	assert.Equal(t, sql.NullString{String: "x", Valid: true}, Optional("x"))
	assert.Equal(t, sql.NullString{}, Day(nil))
	assert.Equal(t, sql.NullString{String: "2026-12-26", Valid: true}, Day(&day))
}
