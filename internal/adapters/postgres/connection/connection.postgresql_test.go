package connection

import (
	"context"
	"database/sql/driver"
	"errors"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	company   = "aaaaaaaa-0000-4000-8000-000000000001"
	pixTable  = `[{"paymentMethod":"PIX","installmentsFrom":1,"installmentsTo":1,"rate":"0.99"}]`
	keepsFees = `{"cancellation":"NEVER","chargeback":"ALWAYS"}`
)

var (
	errDown  = errors.New("connection refused")
	created  = time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	pixRates = []domain.AgreedRate{{PaymentMethod: "PIX", InstallmentsFrom: 1, InstallmentsTo: 1, Rate: decimal.RequireFromString("0.99")}}
	keeping  = domain.ReversalRule{Cancellation: domain.FeeReturnNever, Chargeback: domain.FeeReturnAlways}
)

func rows(values ...[]driver.Value) *sqlmock.Rows {
	return sqlmock.NewRows([]string{
		"id", "receivables_account_id", "acquirer_type", "display_name", "credentials_encrypted", "status", "auto_sync_enabled", "sync_interval_minutes",
		"last_sync_at", "last_sync_status", "last_sync_error", "created_at", "updated_at", "agreed_rates", "reversal_rule",
	}).AddRows(values...)
}

func stored(rates, rule string) []driver.Value {
	return []driver.Value{"conn", "acc", "SUMUP", "SumUp", "sealed", "ACTIVE", true, 60, nil, "", nil, created, created, []byte(rates), []byte(rule)}
}

func repository(t *testing.T) (*PostgreSQLRepository, sqlmock.Sqlmock) {
	t.Helper()

	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, mock.ExpectationsWereMet()) })

	return NewPostgreSQLRepository(db), mock
}

// TestCreate tests the table of rates, which is never null.
func TestCreate(t *testing.T) {
	repo, mock := repository(t)
	conn := &domain.AcquirerConnection{ReceivablesAccountID: "acc", AcquirerType: domain.AcquirerSumUp, DisplayName: "SumUp", CredentialsEncrypted: "sealed",
		Status: domain.ConnectionStatusActive, AutoSyncEnabled: true, SyncIntervalMinutes: 60, AgreedRates: pixRates}

	mock.ExpectExec("INSERT INTO acquirer_connections").WithArgs(sqlmock.AnyArg(), "acc", "SUMUP", "SumUp", "sealed", "ACTIVE", true, 60,
		sqlmock.AnyArg(), sqlmock.AnyArg(), pixTable).WillReturnResult(sqlmock.NewResult(0, 1))
	require.NoError(t, repo.Create(context.Background(), conn))
	assert.NotEmpty(t, conn.ID)

	mock.ExpectExec("INSERT INTO acquirer_connections").WithArgs("conn", "", "", "", "", "", false, 0, sqlmock.AnyArg(), sqlmock.AnyArg(), "[]").WillReturnError(errDown)
	require.ErrorIs(t, repo.Create(context.Background(), &domain.AcquirerConnection{ID: "conn"}), errDown)
}

// TestFind tests that the rates and the rule are read, and what happens when they are not JSON.
func TestFind(t *testing.T) {
	repo, mock := repository(t)
	mock.ExpectQuery("FROM acquirer_connections WHERE id = ").WithArgs("conn").WillReturnRows(rows(stored(pixTable, keepsFees)))

	conn, err := repo.Find(context.Background(), "conn")
	require.NoError(t, err)
	assert.Equal(t, &domain.AcquirerConnection{ID: "conn", ReceivablesAccountID: "acc", AcquirerType: domain.AcquirerSumUp, DisplayName: "SumUp",
		CredentialsEncrypted: "sealed", Status: domain.ConnectionStatusActive, AutoSyncEnabled: true, SyncIntervalMinutes: 60, CreatedAt: created, UpdatedAt: created,
		AgreedRates: pixRates, ReversalRule: keeping}, conn)

	mock.ExpectQuery("SELECT").WillReturnRows(rows())

	_, err = repo.Find(context.Background(), "conn")
	require.ErrorIs(t, err, domain.ErrConnectionNotFound)

	mock.ExpectQuery("SELECT").WillReturnRows(rows(stored("?", keepsFees)))

	_, err = repo.Find(context.Background(), "conn")
	require.ErrorContains(t, err, "failed to query acquirer connection")
}

// TestFindLists tests the connections of an account, and the ones the worker syncs.
func TestFindLists(t *testing.T) {
	repo, mock := repository(t)
	mock.ExpectQuery("WHERE receivables_account_id = .+ ORDER BY created_at DESC").WithArgs("acc").WillReturnRows(rows(stored("[]", keepsFees)))

	connections, err := repo.FindByAccount(context.Background(), "acc")
	require.NoError(t, err)
	assert.Len(t, connections, 1)

	mock.ExpectQuery("WHERE status = 'ACTIVE' AND auto_sync_enabled = true").WillReturnRows(rows(stored("[]", keepsFees), stored("[]", keepsFees)))

	connections, err = repo.FindActive(context.Background())
	require.NoError(t, err)
	assert.Len(t, connections, 2)
}

// TestFindOverviews tests the totals and the fees of a connection, and that one without sales has empty lists instead of null.
func TestFindOverviews(t *testing.T) {
	overviews := func(values ...[]driver.Value) *sqlmock.Rows {
		return sqlmock.NewRows([]string{
			"id", "receivables_account_id", "acquirer_type", "display_name", "status", "auto_sync_enabled", "sync_interval_minutes", "last_sync_at",
			"last_sync_status", "last_sync_error", "created_at", "updated_at", "amount", "overdue", "day", "next_amount", "count", "gross", "fee", "fees",
			"agreed_rates", "reversal_rule",
		}).AddRows(values...)
	}

	repo, mock := repository(t)
	mock.ExpectQuery("FROM acquirer_connections").WithArgs(nil, domain.SalesFeeWindowDays).WillReturnRows(overviews(
		[]driver.Value{"c1", "a1", "SUMUP", "SumUp", "ACTIVE", true, 60, nil, "", nil, created, created, "194", "97", created, "97", 2, "150", "4.5",
			[]byte(`[{"cardBrand": "VISA", "paymentMethod": "CREDIT_CARD", "installmentsCount": 3, "count": 2, "grossAmount": 150.0000, "feeAmount": 4.5000}]`),
			[]byte(pixTable), []byte(keepsFees)},
		[]driver.Value{"c2", "a1", "PAGBANK", "PagBank", "ACTIVE", true, 60, nil, "", nil, created, created, "0", "0", nil, nil, 0, "0", "0",
			[]byte("[]"), []byte("[]"), []byte(keepsFees)},
	))

	items, err := repo.FindOverviews(context.Background(), "")
	require.NoError(t, err)
	require.Len(t, items, 2)
	assert.Equal(t, "97", items[0].Receivable.NextAmount.String())
	require.Len(t, items[0].Fees, 1)
	assert.Equal(t, 3, items[0].Fees[0].InstallmentsCount)
	assert.True(t, items[0].Fees[0].FeeAmount.Equal(decimal.RequireFromString("4.5")))
	assert.Equal(t, pixRates, items[0].AgreedRates)
	assert.Equal(t, keeping, items[0].Reversal)
	assert.Nil(t, items[1].Receivable.NextAmount)
	assert.Equal(t, []domain.AgreedRate{}, items[1].AgreedRates)
	assert.NotNil(t, items[1].Fees)
	assert.Empty(t, items[1].Fees)

	mock.ExpectQuery("FROM acquirer_connections").WithArgs(company, domain.SalesFeeWindowDays).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("c1"))

	_, err = repo.FindOverviews(context.Background(), company)
	require.ErrorContains(t, err, "failed to read connection overviews")
}

// TestUpdates tests what each update writes, and that a connection that does not exist is an error.
func TestUpdates(t *testing.T) {
	message := "HTTP 503"

	for what, tc := range map[string]struct {
		args   []driver.Value
		update func(*PostgreSQLRepository) error
	}{
		"last_sync_status": {[]driver.Value{"conn", "ERROR", message, created}, func(r *PostgreSQLRepository) error {
			return r.UpdateSyncState(context.Background(), "conn", "ERROR", &message, created)
		}},
		"credentials_encrypted": {[]driver.Value{"conn", "sealed", "INACTIVE"}, func(r *PostgreSQLRepository) error {
			return r.UpdateCredentials(context.Background(), "conn", "sealed", domain.ConnectionStatusInactive)
		}},
		"agreed_rates": {[]driver.Value{"conn", pixTable}, func(r *PostgreSQLRepository) error {
			return r.UpdateAgreedRates(context.Background(), "conn", pixRates)
		}},
		"reversal_rule": {[]driver.Value{"conn", keepsFees}, func(r *PostgreSQLRepository) error {
			return r.UpdateReversalRule(context.Background(), "conn", keeping)
		}},
	} {
		t.Run(what, func(t *testing.T) {
			repo, mock := repository(t)
			mock.ExpectExec("UPDATE acquirer_connections SET " + what).WithArgs(tc.args...).WillReturnResult(sqlmock.NewResult(0, 1))
			require.NoError(t, tc.update(repo))

			mock.ExpectExec("UPDATE acquirer_connections").WillReturnResult(sqlmock.NewResult(0, 0))
			require.ErrorIs(t, tc.update(repo), domain.ErrConnectionNotFound)
		})
	}
}
