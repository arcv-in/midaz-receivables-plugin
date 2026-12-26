package sale

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	errDown = errors.New("connection refused")
	sold    = time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
)

func repository(t *testing.T) (*PostgreSQLRepository, sqlmock.Sqlmock) {
	t.Helper()

	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, mock.ExpectationsWereMet()) })

	return NewPostgreSQLRepository(db), mock
}

func aSale() *domain.Sale {
	return &domain.Sale{
		ConnectionID: "conn", ReceivablesAccountID: "acc", Acquirer: domain.AcquirerSumUp, NSU: "NSU1", TID: "TID", SaleDate: sold,
		GrossAmount: decimal.NewFromInt(150), TotalMDRFee: decimal.RequireFromString("4.5"), TotalNetAmount: decimal.RequireFromString("145.5"),
		InstallmentsCount: 1, PaymentMethod: "CREDIT_CARD", Customer: &domain.Customer{Name: "Rita Alves", Document: "52998224725"}, PayerName: "RITA A SILVA",
		Installments: []domain.Installment{{InstallmentNumber: 1, GrossAmount: decimal.NewFromInt(150), MDRFee: decimal.RequireFromString("4.5"),
			NetAmount: decimal.RequireFromString("145.5"), ExpectedSettlementDate: sold.AddDate(0, 1, 0)}},
	}
}

// TestSave tests that a sale that arrives again comes back with the installment that was already there: its id and the Midaz transactions
// already posted, and not the values just generated. That is what lets the caller skip what was booked.
func TestSave(t *testing.T) {
	repo, mock := repository(t)
	mock.ExpectBegin()
	mock.ExpectQuery("INSERT INTO acquirer_sales").WithArgs(sqlmock.AnyArg(), "conn", "acc", "SUMUP", "NSU1", "TID", "", sold, "150", "4.5", "145.5",
		1, "CREDIT_CARD", "", sqlmock.AnyArg(), false, "Rita Alves", "52998224725", "", "", "RITA A SILVA").
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("existing-sale"))
	mock.ExpectQuery("INSERT INTO receivables_installments").WithArgs(sqlmock.AnyArg(), "existing-sale", "conn", "acc", "SUMUP", "NSU1", 1, "150", "4.5", "145.5",
		sold.AddDate(0, 1, 0), "PENDING_SETTLEMENT", nil, sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows([]string{"id", "status", "midaz_funding_tx_id", "midaz_receivable_tx_id"}).AddRow("existing-inst", "RECONCILED", "fund-tx", "rec-tx"))
	mock.ExpectCommit()

	sale := aSale()
	require.NoError(t, repo.Save(context.Background(), sale))
	assert.Equal(t, "existing-sale", sale.ID)

	inst := sale.Installments[0]
	assert.Equal(t, "existing-inst", inst.ID)
	assert.Equal(t, domain.InstallmentStatusReconciled, inst.Status)
	assert.Equal(t, "fund-tx", *inst.MidazFundingTxID)
	assert.Equal(t, "rec-tx", *inst.MidazReceivableTxID)
}

// TestSave_Failures tests that a failure leaves nothing behind.
func TestSave_Failures(t *testing.T) {
	saleRow := sqlmock.NewRows([]string{"id"}).AddRow("sale")
	installmentRow := func() *sqlmock.Rows {
		return sqlmock.NewRows([]string{"id", "status", "midaz_funding_tx_id", "midaz_receivable_tx_id"}).AddRow("inst", "PENDING_SETTLEMENT", nil, nil)
	}

	for name, expect := range map[string]func(sqlmock.Sqlmock){
		"begin": func(m sqlmock.Sqlmock) { m.ExpectBegin().WillReturnError(errDown) },
		"sale": func(m sqlmock.Sqlmock) {
			m.ExpectBegin()
			m.ExpectQuery("INSERT INTO acquirer_sales").WillReturnError(errDown)
			m.ExpectRollback()
		},
		"installment": func(m sqlmock.Sqlmock) {
			m.ExpectBegin()
			m.ExpectQuery("INSERT INTO acquirer_sales").WillReturnRows(saleRow)
			m.ExpectQuery("INSERT INTO receivables_installments").WillReturnError(errDown)
			m.ExpectRollback()
		},
		"commit": func(m sqlmock.Sqlmock) {
			m.ExpectBegin()
			m.ExpectQuery("INSERT INTO acquirer_sales").WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("sale"))
			m.ExpectQuery("INSERT INTO receivables_installments").WillReturnRows(installmentRow())
			m.ExpectCommit().WillReturnError(errDown)
		},
	} {
		t.Run(name, func(t *testing.T) {
			repo, mock := repository(t)
			expect(mock)
			require.ErrorIs(t, repo.Save(context.Background(), aSale()), errDown)
		})
	}
}

// TestFindByNSU tests the sale inside its connection.
func TestFindByNSU(t *testing.T) {
	columns := []string{"id", "connection_id", "receivables_account_id", "acquirer", "nsu", "tid", "authorization_code", "sale_date", "gross_amount",
		"total_mdr_fee", "total_net_amount", "installments_count", "payment_method", "card_brand", "created_at", "fee_estimated"}

	repo, mock := repository(t)
	mock.ExpectQuery("FROM acquirer_sales WHERE connection_id = .+ AND nsu = ").WithArgs("conn", "NSU1").
		WillReturnRows(sqlmock.NewRows(columns).AddRow("sale", "conn", "acc", "SUMUP", "NSU1", "TID", "", sold, "100", "3", "97", 1, "PIX", "", sold, true))

	sale, err := repo.FindByNSU(context.Background(), "conn", "NSU1")
	require.NoError(t, err)
	assert.Equal(t, "sale", sale.ID)
	assert.Equal(t, "3", sale.TotalMDRFee.String())
	assert.True(t, sale.FeeEstimated)

	mock.ExpectQuery("SELECT").WillReturnRows(sqlmock.NewRows(columns))

	_, err = repo.FindByNSU(context.Background(), "conn", "NSU1")
	require.ErrorIs(t, err, domain.ErrSaleNotFound)

	mock.ExpectQuery("SELECT").WillReturnError(errDown)

	_, err = repo.FindByNSU(context.Background(), "conn", "NSU1")
	require.ErrorIs(t, err, errDown)
}
