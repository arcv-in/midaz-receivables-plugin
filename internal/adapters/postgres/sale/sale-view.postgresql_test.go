package sale

import (
	"context"
	"database/sql/driver"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	company = "aaaaaaaa-0000-4000-8000-000000000001"
	saleID  = "aaaaaaaa-0000-4000-8000-000000000009"
	connID  = "aaaaaaaa-0000-4000-8000-000000000003"
)

// viewRows are sales as the screens show them, after these columns.
func viewRows(first []string, values ...[]driver.Value) *sqlmock.Rows {
	return sqlmock.NewRows(append(first, "id", "connection_id", "acquirer", "nsu", "authorization_code", "sale_date", "sale_day", "gross_amount",
		"total_mdr_fee", "total_net_amount", "installments_count", "payment_method", "card_brand", "status", "settled", "next_date", "fee_estimated",
		"customer_name", "customer_document", "customer_email", "customer_phone", "payer_name", "reversed_day", "reversed_amount", "returned_fee",
		"lost_fee", "pending_debit")).AddRows(values...)
}

func viewOf(customer string, first ...driver.Value) []driver.Value {
	return append(first, saleID, connID, "SUMUP", "NSU1", "", sold, "2026-12-19", "100", "3", "97", 1, "PIX", "", "CANCELLED", 0, nil, false,
		customer, "", "", "", "", "2026-12-20", "100", "0", "3", "100")
}

// TestFind tests that a sale without anything about the customer has no customer.
func TestFind(t *testing.T) {
	repo, mock := repository(t)
	mock.ExpectQuery(`FROM sales WHERE id = \$2::uuid`).WithArgs(company, saleID).WillReturnRows(viewRows(nil, viewOf("Rita Alves")))

	sale, err := repo.Find(context.Background(), company, saleID)
	require.NoError(t, err)
	assert.Equal(t, &domain.Customer{Name: "Rita Alves"}, sale.Customer)
	assert.Equal(t, domain.SaleStatusCancelled, sale.Status)
	assert.Equal(t, "2026-12-20", sale.ReversedDay)

	mock.ExpectQuery("SELECT").WithArgs(nil, saleID).WillReturnRows(viewRows(nil, viewOf("")))

	sale, err = repo.Find(context.Background(), "", saleID)
	require.NoError(t, err)
	assert.Nil(t, sale.Customer)

	mock.ExpectQuery("SELECT").WillReturnRows(viewRows(nil))

	_, err = repo.Find(context.Background(), company, saleID)
	require.ErrorIs(t, err, domain.ErrSaleNotFound)

	mock.ExpectQuery("SELECT").WillReturnError(errDown)

	_, err = repo.Find(context.Background(), company, saleID)
	require.ErrorIs(t, err, errDown)
}

// TestFindAll tests the filters, that the totals use the same ones, and the size of a page.
func TestFindAll(t *testing.T) {
	totals := func() *sqlmock.Rows {
		return sqlmock.NewRows([]string{"count", "gross", "fee", "net", "reversed_count", "reversed"}).AddRow(3, "300", "9", "291", 1, "100")
	}
	from, to, reversedFrom, reversedTo := sold, sold.AddDate(0, 0, 1), sold.AddDate(0, 0, 2), sold.AddDate(0, 0, 3)
	where := `WHERE TRUE AND connection_id = \$2::uuid AND starts_with\(nsu, \$3\) AND status = ANY\(\$4\) AND sale_day >= \$5::date AND sale_day <= \$6::date ` +
		`AND NULLIF\(reversed_day, ''\)::date >= \$7::date AND NULLIF\(reversed_day, ''\)::date <= \$8::date`
	args := []driver.Value{company, connID, "98", `{"CANCELLED","CHARGEBACK"}`, "2026-12-19", "2026-12-20", "2026-12-21", "2026-12-22"}

	repo, mock := repository(t)
	mock.ExpectQuery(where).WithArgs(args...).WillReturnRows(totals())
	mock.ExpectQuery(where + ` ORDER BY sale_date DESC, id LIMIT \$9 OFFSET \$10`).WithArgs(append(args, 200, 40)...).WillReturnRows(viewRows(nil, viewOf("")))

	sales, sums, err := repo.FindAll(context.Background(), domain.SaleListFilter{
		CompanyID: company, ConnectionID: connID, NSU: "98", Statuses: []domain.SaleStatus{domain.SaleStatusCancelled, domain.SaleStatusChargeback},
		From: &from, To: &to, ReversedFrom: &reversedFrom, ReversedTo: &reversedTo, Limit: 1000, Offset: 40,
	})
	require.NoError(t, err)
	assert.Len(t, sales, 1)
	assert.Equal(t, 3, sums.Count)
	assert.Equal(t, "291", sums.NetAmount.String())
	assert.Equal(t, "100", sums.ReversedAmount.String())

	mock.ExpectQuery("SELECT").WithArgs(nil).WillReturnRows(totals())
	mock.ExpectQuery("SELECT").WithArgs(nil, 50, 0).WillReturnRows(viewRows(nil))

	sales, _, err = repo.FindAll(context.Background(), domain.SaleListFilter{Offset: -1})
	require.NoError(t, err)
	assert.Empty(t, sales)

	mock.ExpectQuery("SELECT").WillReturnError(errDown)

	_, _, err = repo.FindAll(context.Background(), domain.SaleListFilter{})
	require.ErrorIs(t, err, errDown)
}

// TestFindChanges tests that the reading goes on from the last sale received.
func TestFindChanges(t *testing.T) {
	changed := time.Date(2026, 12, 23, 10, 0, 0, 123456000, time.UTC)
	first := []string{"company_id", "updated_at"}

	repo, mock := repository(t)
	mock.ExpectQuery(`WHERE \(updated_at, id\) > .+ ORDER BY updated_at, id LIMIT \$4`).WithArgs(nil, changed, saleID, 10).
		WillReturnRows(viewRows(first, viewOf("", company, changed)))

	changes, err := repo.FindChanges(context.Background(), domain.SaleChangeCursor{Since: changed, AfterID: saleID}, 10)
	require.NoError(t, err)
	require.Len(t, changes, 1)
	assert.Equal(t, company, changes[0].CompanyID)
	assert.Equal(t, changed, changes[0].UpdatedAt)
	assert.Equal(t, saleID, changes[0].ID)

	mock.ExpectQuery("SELECT").WithArgs(nil, time.Time{}, nil, 200).WillReturnRows(viewRows(first))

	changes, err = repo.FindChanges(context.Background(), domain.SaleChangeCursor{}, 0)
	require.NoError(t, err)
	assert.Empty(t, changes)
}

// TestSumByKind tests the fee agreed for each kind of sale, which is missing when the table does not have the kind.
func TestSumByKind(t *testing.T) {
	kinds := []string{"month", "connection_id", "acquirer", "payment_method", "card_brand", "installments_count", "fee_estimated", "count", "gross", "fee",
		"reversed_count", "reversed_gross", "agreed_rates"}
	table := []byte(`[{"paymentMethod":"PIX","installmentsFrom":1,"installmentsTo":1,"rate":"0.99"}]`)
	from := sold

	repo, mock := repository(t)
	mock.ExpectQuery("SELECT k.*, c.agreed_rates FROM kinds k").WithArgs(company, connID, "2026-12-19", nil).WillReturnRows(sqlmock.NewRows(kinds).
		AddRow("2026-12", connID, "SUMUP", "PIX", "", 1, false, 2, "200", "2", 0, "0", table).
		AddRow("2026-12", connID, "SUMUP", "CREDIT_CARD", "VISA", 1, false, 1, "100", "3", 1, "50", table))

	slices, err := repo.SumByKind(context.Background(), domain.SalesReportFilter{CompanyID: company, ConnectionID: connID, From: &from})
	require.NoError(t, err)
	require.Len(t, slices, 2)
	assert.Equal(t, "1.98", slices[0].AgreedFee.String())
	assert.Nil(t, slices[1].AgreedFee)

	mock.ExpectQuery("SELECT").WillReturnRows(sqlmock.NewRows(kinds).AddRow("2026-12", connID, "SUMUP", "PIX", "", 1, false, 2, "200", "2", 0, "0", []byte("?")))

	_, err = repo.SumByKind(context.Background(), domain.SalesReportFilter{})
	require.Error(t, err)

	mock.ExpectQuery("SELECT").WillReturnRows(sqlmock.NewRows(kinds[:1]).AddRow("2026-12"))

	_, err = repo.SumByKind(context.Background(), domain.SalesReportFilter{})
	require.Error(t, err)
}

// TestSumLosses tests the sums of the sales undone.
func TestSumLosses(t *testing.T) {
	to := sold

	repo, mock := repository(t)
	mock.ExpectQuery("WHERE reversed_day <> ''").WithArgs(nil, nil, nil, "2026-12-19").
		WillReturnRows(sqlmock.NewRows([]string{"month", "connection_id", "acquirer", "status", "count", "reversed", "lost", "pending"}).
			AddRow("2026-12", connID, "SUMUP", "CHARGEBACK", 1, "100", "3", "100"))

	losses, err := repo.SumLosses(context.Background(), domain.SalesReportFilter{To: &to})
	require.NoError(t, err)
	require.Len(t, losses, 1)
	assert.Equal(t, "3", losses[0].LostFee.String())
	assert.Equal(t, "100", losses[0].PendingDebit.String())
}
