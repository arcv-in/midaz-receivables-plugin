// Package connection keeps the connections to the acquirers, with their encrypted credentials.
package connection

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	libCommons "github.com/LerianStudio/lib-commons/v2/commons"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/postgres/pgutil"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

const columns = `id, receivables_account_id, acquirer_type, display_name,
	credentials_encrypted, status, auto_sync_enabled, sync_interval_minutes,
	last_sync_at, COALESCE(last_sync_status, ''), last_sync_error,
	created_at, updated_at, agreed_rates, reversal_rule`

// Repository provides an interface for operations related to the connections to the acquirers.
//
//go:generate go run go.uber.org/mock/mockgen@v0.6.0 -source=connection.postgresql.go -destination=connection.postgresql_mock.go -package=connection
type Repository interface {
	// Create fills in the dates and, when it is missing, the id.
	Create(ctx context.Context, conn *domain.AcquirerConnection) error
	// Find returns domain.ErrConnectionNotFound when there is none.
	Find(ctx context.Context, id string) (*domain.AcquirerConnection, error)
	// FindByAccount returns the connections of a receivables account, the newest first.
	FindByAccount(ctx context.Context, accountID string) ([]domain.AcquirerConnection, error)
	// FindActive returns the active connections of every company that are synced on their own.
	FindActive(ctx context.Context) ([]domain.AcquirerConnection, error)
	// FindOverviews returns the connections of a company, or every connection when companyID is empty.
	FindOverviews(ctx context.Context, companyID string) ([]domain.ConnectionOverview, error)
	// UpdateSyncState stores the outcome of a sync.
	UpdateSyncState(ctx context.Context, id string, syncStatus string, syncError *string, lastSyncAt time.Time) error
	// UpdateCredentials replaces the encrypted credentials and the status that goes with them.
	UpdateCredentials(ctx context.Context, id, credentialsEncrypted string, status domain.ConnectionStatus) error
	// UpdateAgreedRates stores the whole table of rates agreed with the acquirer.
	UpdateAgreedRates(ctx context.Context, id string, rates []domain.AgreedRate) error
	// UpdateReversalRule stores when the acquirer gives the fee back. It holds for the next sales undone.
	UpdateReversalRule(ctx context.Context, id string, rule domain.ReversalRule) error
}

// PostgreSQLRepository is a PostgreSQL implementation of Repository.
type PostgreSQLRepository struct{ db *sql.DB }

// NewPostgreSQLRepository returns a PostgreSQLRepository on the given database.
func NewPostgreSQLRepository(db *sql.DB) *PostgreSQLRepository { return &PostgreSQLRepository{db: db} }

// Create leaves the reversal rule to its default.
func (r *PostgreSQLRepository) Create(ctx context.Context, conn *domain.AcquirerConnection) error {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "postgres.create_connection")
	defer span.End()

	if conn.ID == "" {
		conn.ID = uuid.NewString()
	}

	now := time.Now().UTC()
	conn.CreatedAt, conn.UpdatedAt = now, now

	rates, err := ratesJSON(conn.AgreedRates)
	if err != nil {
		return err
	}

	_, err = r.db.ExecContext(ctx, `INSERT INTO acquirer_connections (
			id, receivables_account_id, acquirer_type, display_name,
			credentials_encrypted, status, auto_sync_enabled, sync_interval_minutes,
			created_at, updated_at, agreed_rates
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
		conn.ID, conn.ReceivablesAccountID, conn.AcquirerType, conn.DisplayName,
		conn.CredentialsEncrypted, conn.Status, conn.AutoSyncEnabled, conn.SyncIntervalMinutes,
		conn.CreatedAt, conn.UpdatedAt, rates,
	)
	if err != nil {
		return fmt.Errorf("repository: failed to insert acquirer connection: %w", err)
	}

	return nil
}

// Find looks for a connection by its id.
func (r *PostgreSQLRepository) Find(ctx context.Context, id string) (*domain.AcquirerConnection, error) {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "postgres.find_connection")
	defer span.End()

	conn, err := scan(r.db.QueryRowContext(ctx, `SELECT `+columns+` FROM acquirer_connections WHERE id = $1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrConnectionNotFound
	}

	if err != nil {
		return nil, fmt.Errorf("repository: failed to query acquirer connection: %w", err)
	}

	return &conn, nil
}

// FindByAccount orders by the date of creation.
func (r *PostgreSQLRepository) FindByAccount(ctx context.Context, accountID string) ([]domain.AcquirerConnection, error) {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "postgres.find_connections_by_account")
	defer span.End()

	return pgutil.List(ctx, r.db, "connections by account", scan,
		`SELECT `+columns+` FROM acquirer_connections WHERE receivables_account_id = $1 ORDER BY created_at DESC`, accountID)
}

// FindActive leaves out who turned the automatic sync off.
func (r *PostgreSQLRepository) FindActive(ctx context.Context) ([]domain.AcquirerConnection, error) {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "postgres.find_active_connections")
	defer span.End()

	return pgutil.List(ctx, r.db, "active connections", scan,
		`SELECT `+columns+` FROM acquirer_connections WHERE status = 'ACTIVE' AND auto_sync_enabled = true`)
}

// FindOverviews returns the connections, oldest first, with their totals. The credentials are
// not read. Dates are compared with today in Brazil, where the acquirers schedule the payments.
func (r *PostgreSQLRepository) FindOverviews(ctx context.Context, companyID string) ([]domain.ConnectionOverview, error) {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "postgres.find_connection_overviews")
	defer span.End()

	return pgutil.List(ctx, r.db, "connection overviews", scanOverview, `
		WITH today AS (SELECT (NOW() AT TIME ZONE 'America/Sao_Paulo')::date AS day)
		SELECT c.id, c.receivables_account_id, c.acquirer_type, c.display_name, c.status,
		       c.auto_sync_enabled, c.sync_interval_minutes, c.last_sync_at, COALESCE(c.last_sync_status, ''),
		       c.last_sync_error, c.created_at, c.updated_at,
		       open.amount, open.overdue, upcoming.day, upcoming.amount,
		       recent.count, recent.gross, recent.fee, recent.fees, c.agreed_rates, c.reversal_rule
		FROM acquirer_connections c
		JOIN receivables_accounts a ON a.id = c.receivables_account_id
		CROSS JOIN today
		CROSS JOIN LATERAL (
			SELECT COALESCE(SUM(i.net_amount), 0) AS amount,
			       COALESCE(SUM(i.net_amount) FILTER (WHERE i.expected_settlement_date < today.day), 0) AS overdue
			FROM receivables_installments i
			WHERE i.connection_id = c.id AND i.status IN ('PENDING_SETTLEMENT', 'OVERDUE')
		) open
		LEFT JOIN LATERAL (
			SELECT i.expected_settlement_date AS day, SUM(i.net_amount) AS amount
			FROM receivables_installments i
			WHERE i.connection_id = c.id AND i.status IN ('PENDING_SETTLEMENT', 'OVERDUE')
			  AND i.expected_settlement_date >= today.day
			GROUP BY i.expected_settlement_date
			ORDER BY i.expected_settlement_date
			LIMIT 1
		) upcoming ON true
		CROSS JOIN LATERAL (
			SELECT COALESCE(SUM(kind.count), 0) AS count, COALESCE(SUM(kind.gross), 0) AS gross, COALESCE(SUM(kind.fee), 0) AS fee,
			       COALESCE(jsonb_agg(jsonb_build_object(
			           'cardBrand', kind.brand, 'paymentMethod', kind.method, 'installmentsCount', kind.installments,
			           'count', kind.count, 'grossAmount', kind.gross, 'feeAmount', kind.fee
			       ) ORDER BY kind.brand, kind.method, kind.installments) FILTER (WHERE NOT kind.estimated), '[]') AS fees
			FROM (
				SELECT COALESCE(s.card_brand, '') AS brand, s.payment_method AS method, s.installments_count AS installments,
				       s.fee_estimated AS estimated,
				       COUNT(*) AS count, SUM(s.gross_amount) AS gross, SUM(s.total_mdr_fee) AS fee
				FROM acquirer_sales s
				WHERE s.connection_id = c.id AND s.sale_date >= NOW() - make_interval(days => $2)
				  AND NOT EXISTS (SELECT 1 FROM receivables_installments i WHERE i.sale_id = s.id AND i.status = 'CANCELLED')
				GROUP BY 1, 2, 3, 4
			) kind
		) recent
		WHERE $1::uuid IS NULL OR a.company_id = $1::uuid
		ORDER BY c.created_at, c.id`, pgutil.Optional(companyID), domain.SalesFeeWindowDays)
}

// UpdateSyncState moves the date from which the next sync starts.
func (r *PostgreSQLRepository) UpdateSyncState(ctx context.Context, id string, syncStatus string, syncError *string, lastSyncAt time.Time) error {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "postgres.update_connection_sync_state")
	defer span.End()

	return pgutil.UpdateOne(ctx, r.db, "connection sync state", domain.ErrConnectionNotFound, `UPDATE acquirer_connections
		SET last_sync_status = $2, last_sync_error = $3, last_sync_at = $4, updated_at = NOW() WHERE id = $1`,
		id, syncStatus, syncError, lastSyncAt)
}

// UpdateCredentials changes both together, so that an active connection always has a key.
func (r *PostgreSQLRepository) UpdateCredentials(ctx context.Context, id, credentialsEncrypted string, status domain.ConnectionStatus) error {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "postgres.update_connection_credentials")
	defer span.End()

	return pgutil.UpdateOne(ctx, r.db, "connection credentials", domain.ErrConnectionNotFound, `UPDATE acquirer_connections
		SET credentials_encrypted = $2, status = $3, updated_at = NOW() WHERE id = $1`, id, credentialsEncrypted, status)
}

// UpdateAgreedRates replaces the table that was there.
func (r *PostgreSQLRepository) UpdateAgreedRates(ctx context.Context, id string, rates []domain.AgreedRate) error {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "postgres.update_connection_agreed_rates")
	defer span.End()

	table, err := ratesJSON(rates)
	if err != nil {
		return err
	}

	return pgutil.UpdateOne(ctx, r.db, "agreed rates", domain.ErrConnectionNotFound,
		`UPDATE acquirer_connections SET agreed_rates = $2, updated_at = NOW() WHERE id = $1`, id, table)
}

// UpdateReversalRule replaces the rule that was there.
func (r *PostgreSQLRepository) UpdateReversalRule(ctx context.Context, id string, rule domain.ReversalRule) error {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "postgres.update_connection_reversal_rule")
	defer span.End()

	value, err := json.Marshal(rule)
	if err != nil {
		return fmt.Errorf("repository: failed to serialize reversal rule: %w", err)
	}

	return pgutil.UpdateOne(ctx, r.db, "reversal rule", domain.ErrConnectionNotFound,
		`UPDATE acquirer_connections SET reversal_rule = $2, updated_at = NOW() WHERE id = $1`, id, string(value))
}

func scan(row pgutil.Row) (domain.AcquirerConnection, error) {
	var (
		conn        domain.AcquirerConnection
		rates, rule []byte
	)

	if err := row.Scan(
		&conn.ID, &conn.ReceivablesAccountID, &conn.AcquirerType, &conn.DisplayName,
		&conn.CredentialsEncrypted, &conn.Status, &conn.AutoSyncEnabled, &conn.SyncIntervalMinutes,
		&conn.LastSyncAt, &conn.LastSyncStatus, &conn.LastSyncError,
		&conn.CreatedAt, &conn.UpdatedAt, &rates, &rule,
	); err != nil {
		return conn, err
	}

	return conn, errors.Join(json.Unmarshal(rates, &conn.AgreedRates), json.Unmarshal(rule, &conn.ReversalRule))
}

func scanOverview(row pgutil.Row) (domain.ConnectionOverview, error) {
	var (
		o                   domain.ConnectionOverview
		nextAmount          decimal.NullDecimal
		fees, agreed, rules []byte
	)

	if err := row.Scan(
		&o.ID, &o.ReceivablesAccountID, &o.AcquirerType, &o.DisplayName, &o.Status,
		&o.AutoSyncEnabled, &o.SyncIntervalMinutes, &o.LastSyncAt, &o.LastSyncStatus,
		&o.LastSyncError, &o.CreatedAt, &o.UpdatedAt,
		&o.Receivable.Amount, &o.Receivable.OverdueAmount, &o.Receivable.NextDate, &nextAmount,
		&o.RecentSales.Count, &o.RecentSales.GrossAmount, &o.RecentSales.FeeAmount, &fees, &agreed, &rules,
	); err != nil {
		return o, err
	}

	if nextAmount.Valid {
		o.Receivable.NextAmount = &nextAmount.Decimal
	}

	return o, errors.Join(json.Unmarshal(fees, &o.Fees), json.Unmarshal(agreed, &o.AgreedRates), json.Unmarshal(rules, &o.Reversal))
}

func ratesJSON(rates []domain.AgreedRate) (string, error) {
	if rates == nil {
		return "[]", nil // null would break the reading
	}

	table, err := json.Marshal(rates)
	if err != nil {
		return "", fmt.Errorf("repository: failed to serialize agreed rates: %w", err)
	}

	return string(table), nil
}
