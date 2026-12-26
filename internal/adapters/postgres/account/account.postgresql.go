// Package account keeps the receivables accounts.
package account

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	libCommons "github.com/LerianStudio/lib-commons/v2/commons"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/postgres/pgutil"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
	"github.com/google/uuid"
)

const columns = `id, organization_id, ledger_id, midaz_account_id, parent_account_id,
	mother_account_alias, account_alias, mdr_revenue_account_alias, fee_account_alias, checking_account_alias,
	name, status, created_at, updated_at, company_id`

// Repository provides an interface for operations related to receivables accounts.
//
//go:generate go run go.uber.org/mock/mockgen@v0.6.0 -source=account.postgresql.go -destination=account.postgresql_mock.go -package=account
type Repository interface {
	// Create fills in the dates and, when it is missing, the id.
	Create(ctx context.Context, account *domain.ReceivablesAccount) error
	// Find returns domain.ErrAccountNotFound when there is none.
	Find(ctx context.Context, id string) (*domain.ReceivablesAccount, error)
	// FindAll returns the accounts of a company, or every account when companyID is empty. The newest comes first.
	FindAll(ctx context.Context, companyID string) ([]domain.ReceivablesAccount, error)
}

// PostgreSQLRepository is a PostgreSQL implementation of Repository.
type PostgreSQLRepository struct{ db *sql.DB }

// NewPostgreSQLRepository returns a PostgreSQLRepository on the given database.
func NewPostgreSQLRepository(db *sql.DB) *PostgreSQLRepository { return &PostgreSQLRepository{db: db} }

// Create inserts an account with the aliases of its subaccounts.
func (r *PostgreSQLRepository) Create(ctx context.Context, account *domain.ReceivablesAccount) error {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "postgres.create_account")
	defer span.End()

	if account.ID == "" {
		account.ID = uuid.NewString()
	}

	now := time.Now().UTC()
	account.CreatedAt, account.UpdatedAt = now, now

	_, err := r.db.ExecContext(ctx, `INSERT INTO receivables_accounts (`+columns+`)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)`,
		account.ID, account.OrganizationID, account.LedgerID, account.MidazAccountID, account.ParentAccountID,
		pgutil.Optional(account.MotherAccountAlias), account.AccountAlias, pgutil.Optional(account.MDRRevenueAccountAlias),
		pgutil.Optional(account.FeeAccountAlias), account.CheckingAccountAlias,
		account.Name, account.Status, account.CreatedAt, account.UpdatedAt, pgutil.Optional(account.CompanyID),
	)
	if err != nil {
		return fmt.Errorf("repository: failed to insert receivables account: %w", err)
	}

	return nil
}

// Find looks for an account by its id.
func (r *PostgreSQLRepository) Find(ctx context.Context, id string) (*domain.ReceivablesAccount, error) {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "postgres.find_account")
	defer span.End()

	account, err := scan(r.db.QueryRowContext(ctx, `SELECT `+columns+` FROM receivables_accounts WHERE id = $1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrAccountNotFound
	}

	if err != nil {
		return nil, fmt.Errorf("repository: failed to query receivables account: %w", err)
	}

	return &account, nil
}

// FindAll orders by the date of creation.
func (r *PostgreSQLRepository) FindAll(ctx context.Context, companyID string) ([]domain.ReceivablesAccount, error) {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "postgres.find_accounts")
	defer span.End()

	return pgutil.List(ctx, r.db, "receivables accounts", scan, `SELECT `+columns+` FROM receivables_accounts
		WHERE $1::uuid IS NULL OR company_id = $1::uuid ORDER BY created_at DESC`, pgutil.Optional(companyID))
}

func scan(row pgutil.Row) (domain.ReceivablesAccount, error) {
	var (
		account                   domain.ReceivablesAccount
		mother, mdr, fee, company sql.NullString
	)

	err := row.Scan(
		&account.ID, &account.OrganizationID, &account.LedgerID, &account.MidazAccountID, &account.ParentAccountID,
		&mother, &account.AccountAlias, &mdr, &fee, &account.CheckingAccountAlias,
		&account.Name, &account.Status, &account.CreatedAt, &account.UpdatedAt, &company,
	)

	account.MotherAccountAlias, account.MDRRevenueAccountAlias = mother.String, mdr.String
	account.FeeAccountAlias, account.CompanyID = fee.String, company.String

	return account, err
}
