package installment

import (
	"context"
	"database/sql/driver"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const company = "aaaaaaaa-0000-4000-8000-000000000001"

var today = time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)

// rows are installments with these columns more.
func rows(more []string, values ...[]driver.Value) *sqlmock.Rows {
	return sqlmock.NewRows(append([]string{
		"id", "sale_id", "connection_id", "receivables_account_id", "acquirer", "nsu", "installment_number", "gross_amount", "mdr_fee", "net_amount",
		"expected_settlement_date", "actual_settlement_date", "status", "midaz_receivable_tx_id", "midaz_settlement_tx_id", "reconciliation_id",
		"reversal_reason", "reversed_at", "acquirer_debit_amount", "lost_fee", "debit_reconciliation_id", "debited_at", "created_at", "updated_at",
	}, more...)).AddRows(values...)
}

func stored(id string, more ...driver.Value) []driver.Value {
	return append([]driver.Value{id, "sale", "conn", "acc", "SUMUP", "NSU1", 1, "100", "3", "97", today, nil, "PENDING_SETTLEMENT",
		"rec-tx", nil, nil, nil, nil, "97", "0", nil, nil, today, today}, more...)
}

func repository(t *testing.T) (*PostgreSQLRepository, sqlmock.Sqlmock) {
	t.Helper()

	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, mock.ExpectationsWereMet()) })

	return NewPostgreSQLRepository(db), mock
}

// TestFind tests that an old code, without connection, is refused when two connections have the same NSU.
func TestFind(t *testing.T) {
	repo, mock := repository(t)
	mock.ExpectQuery("FROM receivables_installments").WithArgs("SUMUP", "NSU1", 1, "conn").WillReturnRows(rows(nil, stored("i1")))

	inst, err := repo.Find(context.Background(), domain.ReceivableRef{ConnectionID: "conn", Acquirer: domain.AcquirerSumUp, NSU: "NSU1", InstallmentNumber: 1})
	require.NoError(t, err)
	assert.Equal(t, "i1", inst.ID)
	assert.Equal(t, "rec-tx", *inst.MidazReceivableTxID)
	assert.Equal(t, "97", inst.AcquirerDebitAmount.String())

	old := domain.ReceivableRef{Acquirer: domain.AcquirerSumUp, NSU: "NSU1", InstallmentNumber: 1}

	mock.ExpectQuery("SELECT").WithArgs("SUMUP", "NSU1", 1, "").WillReturnRows(rows(nil, stored("i1"), stored("i2")))

	_, err = repo.Find(context.Background(), old)
	require.ErrorIs(t, err, domain.ErrInstallmentAmbiguous)

	mock.ExpectQuery("SELECT").WillReturnRows(rows(nil))

	_, err = repo.Find(context.Background(), old)
	require.ErrorIs(t, err, domain.ErrInstallmentNotFound)

	mock.ExpectQuery("SELECT").WillReturnError(context.DeadlineExceeded)

	_, err = repo.Find(context.Background(), old)
	require.ErrorIs(t, err, context.DeadlineExceeded)
}

// TestFindBySale tests that the funding comes too: undoing the sale needs it.
func TestFindBySale(t *testing.T) {
	repo, mock := repository(t)
	mock.ExpectQuery("i.midaz_funding_tx_id FROM receivables_installments .+ ORDER BY installment_number ASC").WithArgs("conn", "NSU1").
		WillReturnRows(rows([]string{"midaz_funding_tx_id"}, stored("i1", "fund-tx"), stored("i2", nil)))

	installments, err := repo.FindBySale(context.Background(), "conn", "NSU1")
	require.NoError(t, err)
	require.Len(t, installments, 2)
	assert.Equal(t, "fund-tx", *installments[0].MidazFundingTxID)
	assert.Nil(t, installments[1].MidazFundingTxID)
}

// TestFindCalendar tests that each installment comes with its sale, and the filters.
func TestFindCalendar(t *testing.T) {
	sale := []string{"sale_date", "payment_method", "card_brand", "installments_count", "fee_estimated"}

	repo, mock := repository(t)
	mock.ExpectQuery(`FROM receivables_installments WHERE TRUE AND receivables_account_id = \$1\s+ORDER BY`).WithArgs("acc", 100, 0).
		WillReturnRows(rows(sale, stored("i1", today, "CREDIT_CARD", "VISA", 3, true)))

	installments, err := repo.FindCalendar(context.Background(), domain.CalendarFilter{ReceivablesAccountID: "acc", Offset: -1})
	require.NoError(t, err)
	require.Len(t, installments, 1)
	assert.Equal(t, today, *installments[0].SaleDate)
	assert.Equal(t, "CREDIT_CARD", installments[0].PaymentMethod)
	assert.Equal(t, "VISA", installments[0].CardBrand)
	assert.Equal(t, 3, installments[0].InstallmentsCount)
	assert.True(t, installments[0].FeeEstimated)

	acquirer, status, end := domain.AcquirerSumUp, domain.InstallmentStatusOverdue, today.AddDate(0, 0, 7)

	mock.ExpectQuery(`WHERE TRUE AND receivables_account_id IN \(SELECT id FROM receivables_accounts WHERE company_id = \$1\) AND connection_id = \$2 `+
		`AND acquirer = \$3 AND status = \$4 AND expected_settlement_date >= \$5 AND expected_settlement_date <= \$6\s+ORDER BY .+ LIMIT \$7 OFFSET \$8`).
		WithArgs(company, "conn", "SUMUP", "OVERDUE", today, end, 20, 40).WillReturnRows(rows(sale))

	installments, err = repo.FindCalendar(context.Background(), domain.CalendarFilter{
		CompanyID: company, ConnectionID: "conn", Acquirer: &acquirer, Status: &status, StartDate: &today, EndDate: &end, Limit: 20, Offset: 40,
	})
	require.NoError(t, err)
	assert.Equal(t, []domain.Installment{}, installments)
}

// TestFindAgenda tests the sums of a day.
func TestFindAgenda(t *testing.T) {
	repo, mock := repository(t)
	mock.ExpectQuery("GROUP BY i.expected_settlement_date").WithArgs(company, nil).
		WillReturnRows(sqlmock.NewRows([]string{"day", "connection", "acquirer", "count", "gross", "fee", "net", "overdue"}).
			AddRow("2026-12-19", "conn", "SUMUP", 2, "200", "6", "194", true))

	agenda, err := repo.FindAgenda(context.Background(), company, "")
	require.NoError(t, err)
	require.Len(t, agenda, 1)
	assert.Equal(t, "2026-12-19", agenda[0].Date)
	assert.Equal(t, "194", agenda[0].NetAmount.String())
	assert.True(t, agenda[0].Overdue)
}

// TestUpdates tests what each update writes, and that an installment that does not exist is an error.
func TestUpdates(t *testing.T) {
	debt := decimal.NewFromInt(97)
	reversal := domain.InstallmentReversal{Status: domain.InstallmentStatusChargeback, Reason: "fraude", ReversedAt: today, AcquirerDebitAmount: &debt, LostFee: decimal.NewFromInt(3)}

	for what, tc := range map[string]struct {
		args   []driver.Value
		update func(*PostgreSQLRepository) error
	}{
		"midaz_funding_tx_id = ": {[]driver.Value{"i1", "tx"}, func(r *PostgreSQLRepository) error {
			return r.UpdateFundingTxID(context.Background(), "i1", "tx")
		}},
		"midaz_receivable_tx_id = ": {[]driver.Value{"i1", "tx"}, func(r *PostgreSQLRepository) error {
			return r.UpdateReceivableTxID(context.Background(), "i1", "tx")
		}},
		"status = 'RECONCILED', midaz_settlement_tx_id = ": {[]driver.Value{"i1", "tx", "group", today}, func(r *PostgreSQLRepository) error {
			return r.MarkReconciled(context.Background(), "i1", "tx", "group", today)
		}},
		`status = \$2, reversal_reason = `: {[]driver.Value{"i1", "CHARGEBACK", "fraude", today, "97", "3"}, func(r *PostgreSQLRepository) error {
			return r.MarkReversed(context.Background(), "i1", reversal)
		}},
		"debit_reconciliation_id = ": {[]driver.Value{"i1", "group", today}, func(r *PostgreSQLRepository) error {
			return r.MarkDebitTaken(context.Background(), "i1", "group", today)
		}},
	} {
		t.Run(what, func(t *testing.T) {
			repo, mock := repository(t)
			mock.ExpectExec("UPDATE receivables_installments SET " + what).WithArgs(tc.args...).WillReturnResult(sqlmock.NewResult(0, 1))
			require.NoError(t, tc.update(repo))

			mock.ExpectExec("UPDATE receivables_installments").WillReturnResult(sqlmock.NewResult(0, 0))
			require.ErrorIs(t, tc.update(repo), domain.ErrInstallmentNotFound)
		})
	}
}
