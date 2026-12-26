// Package sale keeps the sales the acquirers reported.
package sale

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	libCommons "github.com/LerianStudio/lib-commons/v2/commons"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
	"github.com/google/uuid"
)

// Repository provides an interface for operations related to the sales. In the ones that take a company, an empty one covers every
// company.
//
//go:generate go run go.uber.org/mock/mockgen@v0.6.0 -source=sale.postgresql.go -destination=sale.postgresql_mock.go -package=sale
type Repository interface {
	// Save stores a sale with its installments, or updates the ones already there. The installments come back as they are stored,
	// which tells what was already posted for them.
	Save(ctx context.Context, sale *domain.Sale) error
	// FindByNSU returns domain.ErrSaleNotFound when there is none. The installments do not come with it.
	FindByNSU(ctx context.Context, connectionID, nsu string) (*domain.Sale, error)
	// Find returns a sale as the screens show it. It returns domain.ErrSaleNotFound when the sale is not of the company.
	Find(ctx context.Context, companyID, id string) (*domain.SaleView, error)
	// FindAll returns one page of sales, newest first, and the totals of the filter.
	FindAll(ctx context.Context, filter domain.SaleListFilter) ([]domain.SaleView, *domain.SalesTotals, error)
	// FindChanges returns sales of every company, the ones that changed first first.
	FindChanges(ctx context.Context, cursor domain.SaleChangeCursor, limit int) ([]domain.SaleChange, error)
	// SumByKind sums the sales by month, connection and kind, the oldest month first.
	SumByKind(ctx context.Context, filter domain.SalesReportFilter) ([]domain.SalesSlice, error)
	// SumLosses sums the sales undone by month, connection and reason, the oldest month first.
	SumLosses(ctx context.Context, filter domain.SalesReportFilter) ([]domain.LossSlice, error)
}

// PostgreSQLRepository is a PostgreSQL implementation of Repository.
type PostgreSQLRepository struct{ db *sql.DB }

// NewPostgreSQLRepository returns a PostgreSQLRepository on the given database.
func NewPostgreSQLRepository(db *sql.DB) *PostgreSQLRepository { return &PostgreSQLRepository{db: db} }

const (
	insertSale = `
		INSERT INTO acquirer_sales (
			id, connection_id, receivables_account_id, acquirer,
			nsu, tid, authorization_code, sale_date,
			gross_amount, total_mdr_fee, total_net_amount,
			installments_count, payment_method, card_brand, created_at, fee_estimated,
			customer_name, customer_document, customer_email, customer_phone, payer_name
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21)
		ON CONFLICT (connection_id, nsu) DO UPDATE SET
			fee_estimated = EXCLUDED.fee_estimated,
			gross_amount = EXCLUDED.gross_amount,
			total_mdr_fee = EXCLUDED.total_mdr_fee,
			total_net_amount = EXCLUDED.total_net_amount,
			customer_name = COALESCE(NULLIF(EXCLUDED.customer_name, ''), acquirer_sales.customer_name),
			customer_document = COALESCE(NULLIF(EXCLUDED.customer_document, ''), acquirer_sales.customer_document),
			customer_email = COALESCE(NULLIF(EXCLUDED.customer_email, ''), acquirer_sales.customer_email),
			customer_phone = COALESCE(NULLIF(EXCLUDED.customer_phone, ''), acquirer_sales.customer_phone),
			payer_name = COALESCE(NULLIF(EXCLUDED.payer_name, ''), acquirer_sales.payer_name),
			updated_at = NOW()
		RETURNING id`

	insertInstallment = `
		INSERT INTO receivables_installments (
			id, sale_id, connection_id, receivables_account_id,
			acquirer, nsu, installment_number,
			gross_amount, mdr_fee, net_amount,
			expected_settlement_date, status,
			midaz_receivable_tx_id, created_at, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)
		ON CONFLICT (connection_id, nsu, installment_number) DO UPDATE SET
			gross_amount = EXCLUDED.gross_amount,
			mdr_fee = EXCLUDED.mdr_fee,
			net_amount = EXCLUDED.net_amount,
			expected_settlement_date = EXCLUDED.expected_settlement_date,
			midaz_receivable_tx_id = COALESCE(receivables_installments.midaz_receivable_tx_id, EXCLUDED.midaz_receivable_tx_id),
			updated_at = NOW()
		RETURNING id, status, midaz_funding_tx_id, midaz_receivable_tx_id`
)

// Save stores everything together or nothing at all.
func (r *PostgreSQLRepository) Save(ctx context.Context, sale *domain.Sale) error {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "postgres.save_sale")
	defer span.End()

	if sale.ID == "" {
		sale.ID = uuid.NewString()
	}

	now := time.Now().UTC()
	sale.CreatedAt = now

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("repository: failed to begin sale transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var customer domain.Customer
	if sale.Customer != nil {
		customer = *sale.Customer
	}

	if err := tx.QueryRowContext(ctx, insertSale,
		sale.ID, sale.ConnectionID, sale.ReceivablesAccountID, sale.Acquirer,
		sale.NSU, sale.TID, sale.AuthorizationCode, sale.SaleDate,
		sale.GrossAmount, sale.TotalMDRFee, sale.TotalNetAmount,
		sale.InstallmentsCount, sale.PaymentMethod, sale.CardBrand, sale.CreatedAt, sale.FeeEstimated,
		customer.Name, customer.Document, customer.Email, customer.Phone, sale.PayerName,
	).Scan(&sale.ID); err != nil {
		return fmt.Errorf("repository: failed to insert/update sale: %w", err)
	}

	for i := range sale.Installments {
		if err := saveInstallment(ctx, tx, sale, &sale.Installments[i], now); err != nil {
			return err
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("repository: failed to commit sale transaction: %w", err)
	}

	return nil
}

// saveInstallment brings back the row as it is stored: for a sale seen before, it is the installment that was already there, with its
// id, its status and the Midaz transactions already posted for it, which lets the caller skip what was already booked.
func saveInstallment(ctx context.Context, tx *sql.Tx, sale *domain.Sale, inst *domain.Installment, now time.Time) error {
	if inst.ID == "" {
		inst.ID = uuid.NewString()
	}

	inst.SaleID, inst.ConnectionID, inst.ReceivablesAccountID = sale.ID, sale.ConnectionID, sale.ReceivablesAccountID
	inst.Acquirer, inst.NSU = sale.Acquirer, sale.NSU
	inst.CreatedAt, inst.UpdatedAt = now, now

	if inst.Status == "" {
		inst.Status = domain.InstallmentStatusPendingSettlement
	}

	if err := tx.QueryRowContext(ctx, insertInstallment,
		inst.ID, inst.SaleID, inst.ConnectionID, inst.ReceivablesAccountID,
		inst.Acquirer, inst.NSU, inst.InstallmentNumber,
		inst.GrossAmount, inst.MDRFee, inst.NetAmount,
		inst.ExpectedSettlementDate, inst.Status,
		inst.MidazReceivableTxID, inst.CreatedAt, inst.UpdatedAt,
	).Scan(&inst.ID, &inst.Status, &inst.MidazFundingTxID, &inst.MidazReceivableTxID); err != nil {
		return fmt.Errorf("repository: failed to insert installment %d: %w", inst.InstallmentNumber, err)
	}

	return nil
}

// FindByNSU looks inside one connection, where the NSU is unique.
func (r *PostgreSQLRepository) FindByNSU(ctx context.Context, connectionID, nsu string) (*domain.Sale, error) {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "postgres.find_sale_by_nsu")
	defer span.End()

	var sale domain.Sale

	err := r.db.QueryRowContext(ctx, `
		SELECT id, connection_id, receivables_account_id, acquirer,
		       nsu, COALESCE(tid, ''), COALESCE(authorization_code, ''), sale_date,
		       gross_amount, total_mdr_fee, total_net_amount,
		       installments_count, payment_method, COALESCE(card_brand, ''), created_at, fee_estimated
		FROM acquirer_sales
		WHERE connection_id = $1 AND nsu = $2`, connectionID, nsu).Scan(
		&sale.ID, &sale.ConnectionID, &sale.ReceivablesAccountID, &sale.Acquirer,
		&sale.NSU, &sale.TID, &sale.AuthorizationCode, &sale.SaleDate,
		&sale.GrossAmount, &sale.TotalMDRFee, &sale.TotalNetAmount,
		&sale.InstallmentsCount, &sale.PaymentMethod, &sale.CardBrand, &sale.CreatedAt, &sale.FeeEstimated,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrSaleNotFound
	}

	if err != nil {
		return nil, fmt.Errorf("repository: failed to query sale: %w", err)
	}

	return &sale, nil
}
