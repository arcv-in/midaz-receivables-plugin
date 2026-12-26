package sale

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	libCommons "github.com/LerianStudio/lib-commons/v2/commons"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/postgres/pgutil"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
	"github.com/lib/pq"
)

const (
	defaultLimit = 50
	maxLimit     = 200
)

// views names every sale of a company ($1) with its day in Brazil and its status. Some acquirer files
// bring the day without the time, stored as midnight UTC: converting it would move the sale to the day before.
const views = `
	WITH sales AS (
		SELECT s.id, s.connection_id, s.acquirer, s.nsu, COALESCE(s.authorization_code, '') AS authorization_code,
		       s.sale_date, day.value AS sale_day, s.gross_amount, s.total_mdr_fee, s.total_net_amount,
		       s.installments_count, s.payment_method, COALESCE(s.card_brand, '') AS card_brand, s.fee_estimated,
		       s.customer_name, s.customer_document, s.customer_email, s.customer_phone, s.payer_name,
		       COALESCE(a.company_id::text, '') AS company_id,
		       GREATEST(s.updated_at, a.updated_at, i.updated_at) AS updated_at,
		       CASE WHEN i.chargeback > 0 THEN 'CHARGEBACK'
		            WHEN i.cancelled > 0 THEN 'CANCELLED'
		            WHEN i.settled = i.total AND i.total > 0 THEN 'SETTLED'
		            WHEN i.next_date < (NOW() AT TIME ZONE 'America/Sao_Paulo')::date THEN 'OVERDUE'
		            ELSE 'OPEN' END AS status,
		       i.settled, i.next_date, COALESCE(to_char(i.reversed_at AT TIME ZONE 'America/Sao_Paulo', 'YYYY-MM-DD'), '') AS reversed_day,
		       i.reversed_amount, i.returned_fee, i.lost_fee, i.pending_debit
		FROM acquirer_sales s
		JOIN receivables_accounts a ON a.id = s.receivables_account_id
		CROSS JOIN LATERAL (
			SELECT CASE WHEN (s.sale_date AT TIME ZONE 'UTC')::time = '00:00'
			            THEN (s.sale_date AT TIME ZONE 'UTC')::date
			            ELSE (s.sale_date AT TIME ZONE 'America/Sao_Paulo')::date END AS value
		) day
		CROSS JOIN LATERAL (
			SELECT COUNT(*) AS total,
			       MAX(updated_at) AS updated_at,
			       COUNT(*) FILTER (WHERE status = 'RECONCILED') AS settled,
			       COUNT(*) FILTER (WHERE status = 'CANCELLED') AS cancelled,
			       COUNT(*) FILTER (WHERE status = 'CHARGEBACK') AS chargeback,
			       MIN(COALESCE(reversed_at, updated_at)) FILTER (WHERE status IN ('CANCELLED', 'CHARGEBACK')) AS reversed_at,
			       SUM(gross_amount) FILTER (WHERE status IN ('CANCELLED', 'CHARGEBACK')) AS reversed_amount,
			       SUM(mdr_fee - lost_fee) FILTER (WHERE status IN ('CANCELLED', 'CHARGEBACK')) AS returned_fee,
			       SUM(lost_fee) FILTER (WHERE status IN ('CANCELLED', 'CHARGEBACK')) AS lost_fee,
			       SUM(CASE WHEN debit_reconciliation_id IS NULL THEN COALESCE(acquirer_debit_amount, 0) ELSE 0 END)
			           FILTER (WHERE status IN ('CANCELLED', 'CHARGEBACK')) AS pending_debit,
			       MIN(expected_settlement_date) FILTER (WHERE status IN ('PENDING_SETTLEMENT', 'OVERDUE')) AS next_date
			FROM receivables_installments
			WHERE connection_id = s.connection_id AND nsu = s.nsu -- indexed, sale_id is not
		) i
		WHERE $1::uuid IS NULL OR a.company_id = $1::uuid
	)`

const viewColumns = `id, connection_id, acquirer, nsu, authorization_code, sale_date, to_char(sale_day, 'YYYY-MM-DD'),
	gross_amount, total_mdr_fee, total_net_amount, installments_count, payment_method, card_brand,
	status, settled, next_date, fee_estimated, customer_name, customer_document, customer_email, customer_phone, payer_name,
	reversed_day, reversed_amount, returned_fee, lost_fee, pending_debit`

// Find looks for a sale by its id.
func (r *PostgreSQLRepository) Find(ctx context.Context, companyID, id string) (*domain.SaleView, error) {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "postgres.find_sale")
	defer span.End()

	sale, err := scanView(r.db.QueryRowContext(ctx, views+` SELECT `+viewColumns+` FROM sales WHERE id = $2::uuid`, pgutil.Optional(companyID), id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrSaleNotFound
	}

	if err != nil {
		return nil, fmt.Errorf("repository: failed to get sale: %w", err)
	}

	return &sale, nil
}

// FindAll gives 50 sales when the filter has no limit, and never more than 200.
func (r *PostgreSQLRepository) FindAll(ctx context.Context, filter domain.SaleListFilter) ([]domain.SaleView, *domain.SalesTotals, error) {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "postgres.find_sales")
	defer span.End()

	args := []any{pgutil.Optional(filter.CompanyID)}
	where := "TRUE"
	add := func(condition string, value any) {
		args = append(args, value)
		where += " AND " + fmt.Sprintf(condition, len(args))
	}

	if filter.ConnectionID != "" {
		add("connection_id = $%d::uuid", filter.ConnectionID)
	}

	if filter.NSU != "" {
		add("starts_with(nsu, $%d)", filter.NSU)
	}

	if len(filter.Statuses) > 0 {
		add("status = ANY($%d)", pq.Array(filter.Statuses))
	}

	if filter.From != nil {
		add("sale_day >= $%d::date", pgutil.Day(filter.From))
	}

	if filter.To != nil {
		add("sale_day <= $%d::date", pgutil.Day(filter.To))
	}

	if filter.ReversedFrom != nil {
		add("NULLIF(reversed_day, '')::date >= $%d::date", pgutil.Day(filter.ReversedFrom))
	}

	if filter.ReversedTo != nil {
		add("NULLIF(reversed_day, '')::date <= $%d::date", pgutil.Day(filter.ReversedTo))
	}

	var t domain.SalesTotals
	if err := r.db.QueryRowContext(ctx, views+strings.ReplaceAll(`
		SELECT COUNT(*),
		       COALESCE(SUM(gross_amount) FILTER (WHERE NOT @reversed), 0),
		       COALESCE(SUM(total_mdr_fee) FILTER (WHERE NOT @reversed), 0),
		       COALESCE(SUM(total_net_amount) FILTER (WHERE NOT @reversed), 0),
		       COUNT(*) FILTER (WHERE @reversed),
		       COALESCE(SUM(gross_amount) FILTER (WHERE @reversed), 0)
		FROM sales WHERE `, "@reversed", `status IN ('CANCELLED', 'CHARGEBACK')`)+where, args...,
	).Scan(&t.Count, &t.GrossAmount, &t.FeeAmount, &t.NetAmount, &t.ReversedCount, &t.ReversedAmount); err != nil {
		return nil, nil, fmt.Errorf("repository: failed to total sales: %w", err)
	}

	limit := filter.Limit
	if limit <= 0 {
		limit = defaultLimit
	}

	args = append(args, min(limit, maxLimit), max(filter.Offset, 0))

	sales, err := pgutil.List(ctx, r.db, "sales", scanView, fmt.Sprintf(`%s SELECT %s FROM sales WHERE %s
		ORDER BY sale_date DESC, id LIMIT $%d OFFSET $%d`, views, viewColumns, where, len(args)-1, len(args)), args...)

	return sales, &t, err
}

// FindChanges pages by position (moment of the change, then id) instead of offset: a sale that changes
// while the caller reads moves to the end of the list and does not push another one out of the next page.
func (r *PostgreSQLRepository) FindChanges(ctx context.Context, cursor domain.SaleChangeCursor, limit int) ([]domain.SaleChange, error) {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "postgres.find_sale_changes")
	defer span.End()

	if limit <= 0 {
		limit = maxLimit
	}

	return pgutil.List(ctx, r.db, "sale changes", func(row pgutil.Row) (change domain.SaleChange, err error) {
		change.SaleView, err = scanViewAfter(row, &change.CompanyID, &change.UpdatedAt)

		return change, err
	}, views+` SELECT company_id, updated_at, `+viewColumns+` FROM sales
		WHERE (updated_at, id) > ($2::timestamptz, COALESCE($3::uuid, '00000000-0000-0000-0000-000000000000'))
		ORDER BY updated_at, id LIMIT $4`,
		sql.NullString{}, cursor.Since, pgutil.Optional(cursor.AfterID), min(limit, maxLimit))
}

// SumByKind also works out the fee agreed for each kind.
func (r *PostgreSQLRepository) SumByKind(ctx context.Context, filter domain.SalesReportFilter) ([]domain.SalesSlice, error) {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "postgres.sum_sales_by_kind")
	defer span.End()

	return pgutil.List(ctx, r.db, "sales report", scanSlice, views+`, kinds AS (
			SELECT to_char(sale_day, 'YYYY-MM') AS month, connection_id, acquirer, payment_method, card_brand, installments_count, fee_estimated,
			       COUNT(*) FILTER (WHERE NOT reversed) AS count,
			       COALESCE(SUM(gross_amount) FILTER (WHERE NOT reversed), 0) AS gross,
			       COALESCE(SUM(total_mdr_fee) FILTER (WHERE NOT reversed), 0) AS fee,
			       COUNT(*) FILTER (WHERE reversed) AS reversed_count,
			       COALESCE(SUM(gross_amount) FILTER (WHERE reversed), 0) AS reversed_gross
			FROM (SELECT *, status IN ('CANCELLED', 'CHARGEBACK') AS reversed FROM sales) s
			WHERE ($2::uuid IS NULL OR connection_id = $2::uuid)
			  AND ($3::date IS NULL OR sale_day >= $3::date) AND ($4::date IS NULL OR sale_day <= $4::date)
			GROUP BY 1, 2, 3, 4, 5, 6, 7
		)
		SELECT k.*, c.agreed_rates FROM kinds k JOIN acquirer_connections c ON c.id = k.connection_id
		ORDER BY k.month, k.connection_id, k.gross DESC, k.payment_method, k.card_brand, k.installments_count, k.fee_estimated`,
		pgutil.Optional(filter.CompanyID), pgutil.Optional(filter.ConnectionID), pgutil.Day(filter.From), pgutil.Day(filter.To))
}

// SumLosses goes by the month in which the sales were undone.
func (r *PostgreSQLRepository) SumLosses(ctx context.Context, filter domain.SalesReportFilter) ([]domain.LossSlice, error) {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "postgres.sum_losses")
	defer span.End()

	return pgutil.List(ctx, r.db, "losses report", func(row pgutil.Row) (s domain.LossSlice, err error) {
		err = row.Scan(&s.Month, &s.ConnectionID, &s.Acquirer, &s.Status, &s.Count, &s.ReversedAmount, &s.LostFee, &s.PendingDebit)

		return s, err
	}, views+`
		SELECT left(reversed_day, 7), connection_id, acquirer, status, COUNT(*), SUM(reversed_amount), SUM(lost_fee), SUM(pending_debit)
		FROM sales
		WHERE reversed_day <> '' AND ($2::uuid IS NULL OR connection_id = $2::uuid)
		  AND ($3::text IS NULL OR reversed_day >= $3::text) AND ($4::text IS NULL OR reversed_day <= $4::text)
		GROUP BY 1, 2, 3, 4 ORDER BY 1, 2, 4`,
		pgutil.Optional(filter.CompanyID), pgutil.Optional(filter.ConnectionID), pgutil.Day(filter.From), pgutil.Day(filter.To))
}

func scanView(row pgutil.Row) (domain.SaleView, error) { return scanViewAfter(row) }

// scanViewAfter reads viewColumns; first receives the columns selected before them.
func scanViewAfter(row pgutil.Row, first ...any) (domain.SaleView, error) {
	var (
		s domain.SaleView
		c domain.Customer
	)

	err := row.Scan(append(first, &s.ID, &s.ConnectionID, &s.Acquirer, &s.NSU, &s.AuthorizationCode, &s.SaleDate, &s.SaleDay,
		&s.GrossAmount, &s.FeeAmount, &s.NetAmount, &s.InstallmentsCount, &s.PaymentMethod, &s.CardBrand,
		&s.Status, &s.SettledCount, &s.NextDate, &s.FeeEstimated, &c.Name, &c.Document, &c.Email, &c.Phone, &s.PayerName,
		&s.ReversedDay, &s.ReversedAmount, &s.ReturnedFee, &s.LostFee, &s.PendingDebit)...)

	if c != (domain.Customer{}) {
		s.Customer = &c
	}

	return s, err
}

func scanSlice(row pgutil.Row) (domain.SalesSlice, error) {
	var (
		s     domain.SalesSlice
		table []byte
		rates []domain.AgreedRate
	)

	if err := row.Scan(&s.Month, &s.ConnectionID, &s.Acquirer, &s.PaymentMethod, &s.CardBrand, &s.InstallmentsCount, &s.FeeEstimated,
		&s.Count, &s.GrossAmount, &s.FeeAmount, &s.ReversedCount, &s.ReversedAmount, &table); err != nil {
		return s, err
	}

	if err := json.Unmarshal(table, &rates); err != nil {
		return s, err
	}

	// The whole sum counts as one sale: the cents may differ a little from the sum of each fee.
	fee, err := domain.EstimateFee(rates, &domain.Sale{
		GrossAmount: s.GrossAmount, PaymentMethod: s.PaymentMethod, CardBrand: s.CardBrand, InstallmentsCount: s.InstallmentsCount,
	})
	if err == nil {
		s.AgreedFee = &fee
	}

	return s, nil // the only error is that the table lacks this kind
}
