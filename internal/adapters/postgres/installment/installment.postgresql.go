// Package installment keeps what each sale still has to be paid.
package installment

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	libCommons "github.com/LerianStudio/lib-commons/v2/commons"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/postgres/pgutil"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
)

const (
	columns = `i.id, i.sale_id, i.connection_id, i.receivables_account_id,
	i.acquirer, i.nsu, i.installment_number, i.gross_amount, i.mdr_fee, i.net_amount,
	i.expected_settlement_date, i.actual_settlement_date, i.status,
	i.midaz_receivable_tx_id, i.midaz_settlement_tx_id, i.reconciliation_id, i.reversal_reason, i.reversed_at,
	i.acquirer_debit_amount, i.lost_fee, i.debit_reconciliation_id, i.debited_at, i.created_at, i.updated_at`

	defaultLimit = 100
)

// Repository provides an interface for operations related to the installments.
//
//go:generate go run go.uber.org/mock/mockgen@v0.6.0 -source=installment.postgresql.go -destination=installment.postgresql_mock.go -package=installment
type Repository interface {
	// Find looks an installment up by the parts of its receivable code. The NSU is only unique inside a connection: without one
	// (codes issued before the connection was part of them), it returns domain.ErrInstallmentAmbiguous when more than one has it.
	// It returns domain.ErrInstallmentNotFound when there is none.
	Find(ctx context.Context, ref domain.ReceivableRef) (*domain.Installment, error)
	// FindBySale returns every installment of a sale, in order.
	FindBySale(ctx context.Context, connectionID, nsu string) ([]domain.Installment, error)
	// FindCalendar returns the installments of a filter with the sale of each one, the first to be paid first.
	FindCalendar(ctx context.Context, filter domain.CalendarFilter) ([]domain.Installment, error)
	// FindAgenda returns the unpaid installments summed by expected day and connection, oldest first. An empty company covers
	// every company.
	FindAgenda(ctx context.Context, companyID, connectionID string) ([]domain.AgendaEntry, error)
	// UpdateFundingTxID links the Midaz transaction that brought the money of the sale to the account of the acquirer.
	UpdateFundingTxID(ctx context.Context, id, txID string) error
	// UpdateReceivableTxID links the pending Midaz transaction to the receivables account.
	UpdateReceivableTxID(ctx context.Context, id, txID string) error
	// MarkReconciled links the installment to the settlement that paid it.
	MarkReconciled(ctx context.Context, id, midazSettlementTxID, reconciliationID string, settlementDate time.Time) error
	// MarkReversed records a cancellation or a chargeback.
	MarkReversed(ctx context.Context, id string, reversal domain.InstallmentReversal) error
	// MarkDebitTaken records the deposit the acquirer took AcquirerDebitAmount from.
	MarkDebitTaken(ctx context.Context, id, reconciliationID string, day time.Time) error
}

// PostgreSQLRepository is a PostgreSQL implementation of Repository.
type PostgreSQLRepository struct{ db *sql.DB }

// NewPostgreSQLRepository returns a PostgreSQLRepository on the given database.
func NewPostgreSQLRepository(db *sql.DB) *PostgreSQLRepository { return &PostgreSQLRepository{db: db} }

// Find reads two rows at most: enough to tell that there is more than one.
func (r *PostgreSQLRepository) Find(ctx context.Context, ref domain.ReceivableRef) (*domain.Installment, error) {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "postgres.find_installment")
	defer span.End()

	found, err := pgutil.List(ctx, r.db, "installment by code", scan, `SELECT `+columns+` FROM receivables_installments i
		WHERE acquirer = $1 AND nsu = $2 AND installment_number = $3 AND ($4 = '' OR connection_id = NULLIF($4, '')::uuid)
		LIMIT 2`, ref.Acquirer, ref.NSU, ref.InstallmentNumber, ref.ConnectionID)

	switch {
	case err != nil:
		return nil, err
	case len(found) == 0:
		return nil, domain.ErrInstallmentNotFound
	case len(found) > 1:
		return nil, domain.ErrInstallmentAmbiguous
	}

	return &found[0], nil
}

// FindBySale also brings the funding transaction, which the cancellation has to undo.
func (r *PostgreSQLRepository) FindBySale(ctx context.Context, connectionID, nsu string) ([]domain.Installment, error) {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "postgres.find_installments_by_sale")
	defer span.End()

	return pgutil.List(ctx, r.db, "installments by sale", func(row pgutil.Row) (domain.Installment, error) {
		var funding *string

		inst, err := scanMore(row, &funding)
		inst.MidazFundingTxID = funding

		return inst, err
	}, `SELECT `+columns+`, i.midaz_funding_tx_id FROM receivables_installments i
		WHERE connection_id = $1 AND nsu = $2 ORDER BY installment_number ASC`, connectionID, nsu)
}

// FindCalendar picks the page before it looks for the sales.
func (r *PostgreSQLRepository) FindCalendar(ctx context.Context, filter domain.CalendarFilter) ([]domain.Installment, error) {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "postgres.find_receivables_calendar")
	defer span.End()

	var args []any

	where := "TRUE"
	add := func(condition string, value any) {
		args = append(args, value)
		where += " AND " + strings.ReplaceAll(condition, "$?", fmt.Sprintf("$%d", len(args)))
	}

	if filter.ReceivablesAccountID != "" {
		add("receivables_account_id = $?", filter.ReceivablesAccountID)
	}

	if filter.CompanyID != "" {
		add("receivables_account_id IN (SELECT id FROM receivables_accounts WHERE company_id = $?)", filter.CompanyID)
	}

	if filter.ConnectionID != "" {
		add("connection_id = $?", filter.ConnectionID)
	}

	if filter.Acquirer != nil {
		add("acquirer = $?", *filter.Acquirer)
	}

	if filter.Status != nil {
		add("status = $?", *filter.Status)
	}

	if filter.StartDate != nil {
		add("expected_settlement_date >= $?", *filter.StartDate)
	}

	if filter.EndDate != nil {
		add("expected_settlement_date <= $?", *filter.EndDate)
	}

	limit := filter.Limit
	if limit <= 0 {
		limit = defaultLimit
	}

	args = append(args, limit, max(filter.Offset, 0))

	return pgutil.List(ctx, r.db, "receivables calendar", scanWithSale, fmt.Sprintf(`
		SELECT %s, s.sale_date, COALESCE(s.payment_method, ''), COALESCE(s.card_brand, ''), COALESCE(s.installments_count, 0), COALESCE(s.fee_estimated, FALSE)
		FROM (
			SELECT * FROM receivables_installments WHERE %s
			ORDER BY expected_settlement_date ASC, id ASC LIMIT $%d OFFSET $%d
		) i
		LEFT JOIN acquirer_sales s ON s.id = i.sale_id
		ORDER BY i.expected_settlement_date ASC, i.id ASC`, columns, where, len(args)-1, len(args)), args...)
}

// FindAgenda compares the days with today in Brazil, the one the acquirers count from.
func (r *PostgreSQLRepository) FindAgenda(ctx context.Context, companyID, connectionID string) ([]domain.AgendaEntry, error) {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "postgres.find_agenda")
	defer span.End()

	return pgutil.List(ctx, r.db, "agenda", func(row pgutil.Row) (e domain.AgendaEntry, err error) {
		err = row.Scan(&e.Date, &e.ConnectionID, &e.Acquirer, &e.Count, &e.GrossAmount, &e.FeeAmount, &e.NetAmount, &e.Overdue)

		return e, err
	}, `
		SELECT to_char(i.expected_settlement_date, 'YYYY-MM-DD'), i.connection_id, i.acquirer, COUNT(*),
		       SUM(i.gross_amount), SUM(i.mdr_fee), SUM(i.net_amount),
		       i.expected_settlement_date < (NOW() AT TIME ZONE 'America/Sao_Paulo')::date
		FROM receivables_installments i
		JOIN receivables_accounts a ON a.id = i.receivables_account_id
		WHERE i.status IN ('PENDING_SETTLEMENT', 'OVERDUE')
		  AND ($1::uuid IS NULL OR a.company_id = $1::uuid)
		  AND ($2::uuid IS NULL OR i.connection_id = $2::uuid)
		GROUP BY i.expected_settlement_date, i.connection_id, i.acquirer
		ORDER BY i.expected_settlement_date, i.acquirer, i.connection_id`, pgutil.Optional(companyID), pgutil.Optional(connectionID))
}

// UpdateFundingTxID is called as soon as the transaction is posted.
func (r *PostgreSQLRepository) UpdateFundingTxID(ctx context.Context, id, txID string) error {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "postgres.update_installment_funding_tx")
	defer span.End()

	return r.update(ctx, "installment funding tx id", `midaz_funding_tx_id = $2`, id, txID)
}

// UpdateReceivableTxID is called as soon as the transaction is posted.
func (r *PostgreSQLRepository) UpdateReceivableTxID(ctx context.Context, id, txID string) error {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "postgres.update_installment_receivable_tx")
	defer span.End()

	return r.update(ctx, "installment receivable tx id", `midaz_receivable_tx_id = $2`, id, txID)
}

// MarkReconciled is called after the settlement is posted.
func (r *PostgreSQLRepository) MarkReconciled(ctx context.Context, id, midazSettlementTxID, reconciliationID string, settlementDate time.Time) error {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "postgres.mark_installment_reconciled")
	defer span.End()

	return r.update(ctx, "reconciled installment",
		`status = 'RECONCILED', midaz_settlement_tx_id = $2, reconciliation_id = $3, actual_settlement_date = $4`,
		id, midazSettlementTxID, reconciliationID, settlementDate)
}

// MarkReversed also corrects the reversal that was there.
func (r *PostgreSQLRepository) MarkReversed(ctx context.Context, id string, reversal domain.InstallmentReversal) error {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "postgres.mark_installment_reversed")
	defer span.End()

	return r.update(ctx, "reversed installment",
		`status = $2, reversal_reason = $3, reversed_at = $4, acquirer_debit_amount = $5, lost_fee = $6`,
		id, reversal.Status, reversal.Reason, reversal.ReversedAt, reversal.AcquirerDebitAmount, reversal.LostFee)
}

// MarkDebitTaken is called after the settlement that nets the debit is posted.
func (r *PostgreSQLRepository) MarkDebitTaken(ctx context.Context, id, reconciliationID string, day time.Time) error {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "postgres.mark_installment_debit_taken")
	defer span.End()

	return r.update(ctx, "debit taken", `debit_reconciliation_id = $2, debited_at = $3`, id, reconciliationID, day)
}

func (r *PostgreSQLRepository) update(ctx context.Context, what, set string, args ...any) error {
	return pgutil.UpdateOne(ctx, r.db, what, domain.ErrInstallmentNotFound,
		`UPDATE receivables_installments SET `+set+`, updated_at = NOW() WHERE id = $1`, args...)
}

func scan(row pgutil.Row) (domain.Installment, error) { return scanMore(row) }

// scanMore reads columns; more receives the ones selected after them.
func scanMore(row pgutil.Row, more ...any) (domain.Installment, error) {
	var inst domain.Installment

	err := row.Scan(append([]any{
		&inst.ID, &inst.SaleID, &inst.ConnectionID, &inst.ReceivablesAccountID,
		&inst.Acquirer, &inst.NSU, &inst.InstallmentNumber, &inst.GrossAmount, &inst.MDRFee, &inst.NetAmount,
		&inst.ExpectedSettlementDate, &inst.ActualSettlementDate, &inst.Status,
		&inst.MidazReceivableTxID, &inst.MidazSettlementTxID, &inst.ReconciliationID, &inst.ReversalReason, &inst.ReversedAt,
		&inst.AcquirerDebitAmount, &inst.LostFee, &inst.DebitReconciliationID, &inst.DebitedAt, &inst.CreatedAt, &inst.UpdatedAt,
	}, more...)...)

	return inst, err
}

func scanWithSale(row pgutil.Row) (domain.Installment, error) {
	var sale domain.Installment

	inst, err := scanMore(row, &sale.SaleDate, &sale.PaymentMethod, &sale.CardBrand, &sale.InstallmentsCount, &sale.FeeEstimated)

	inst.SaleDate, inst.PaymentMethod, inst.CardBrand = sale.SaleDate, sale.PaymentMethod, sale.CardBrand
	inst.InstallmentsCount, inst.FeeEstimated = sale.InstallmentsCount, sale.FeeEstimated

	return inst, err
}
