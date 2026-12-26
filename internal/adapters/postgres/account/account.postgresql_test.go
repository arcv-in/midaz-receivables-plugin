package account

import (
	"context"
	"database/sql/driver"
	"errors"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const company = "aaaaaaaa-0000-4000-8000-000000000001"

var (
	errDown = errors.New("connection refused")
	created = time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
)

func rows(values ...[]driver.Value) *sqlmock.Rows {
	return sqlmock.NewRows([]string{
		"id", "organization_id", "ledger_id", "midaz_account_id", "parent_account_id", "mother_account_alias", "account_alias",
		"mdr_revenue_account_alias", "fee_account_alias", "checking_account_alias", "name", "status", "created_at", "updated_at", "company_id",
	}).AddRows(values...)
}

// TestCreate tests that what an account does not have is stored as NULL.
func TestCreate(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)

	account := &domain.ReceivablesAccount{OrganizationID: "org", LedgerID: "led", MidazAccountID: "midaz", AccountAlias: "@loja_receivables",
		CheckingAccountAlias: "@loja_of_sicredi", Name: "Loja", Status: "ACTIVE", CompanyID: company}

	mock.ExpectExec("INSERT INTO receivables_accounts").WithArgs(sqlmock.AnyArg(), "org", "led", "midaz", nil, nil, "@loja_receivables", nil, nil,
		"@loja_of_sicredi", "Loja", "ACTIVE", sqlmock.AnyArg(), sqlmock.AnyArg(), company).WillReturnResult(sqlmock.NewResult(0, 1))
	require.NoError(t, NewPostgreSQLRepository(db).Create(context.Background(), account))
	assert.NotEmpty(t, account.ID)
	assert.False(t, account.CreatedAt.IsZero())

	id := account.ID

	mock.ExpectExec("INSERT INTO receivables_accounts").WillReturnError(errDown)
	require.ErrorIs(t, NewPostgreSQLRepository(db).Create(context.Background(), account), errDown)
	assert.Equal(t, id, account.ID)
}

// TestFind tests an account from before companies and subaccounts existed, and one that does not exist.
func TestFind(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)

	mock.ExpectQuery("FROM receivables_accounts WHERE id = ").WithArgs("acc").WillReturnRows(rows([]driver.Value{
		"acc", "org", "led", "midaz", nil, nil, "@loja_receivables", "@loja_receivables_mdr", nil, "", "Loja", "ACTIVE", created, created, nil,
	}))

	account, err := NewPostgreSQLRepository(db).Find(context.Background(), "acc")
	require.NoError(t, err)
	assert.Equal(t, &domain.ReceivablesAccount{ID: "acc", OrganizationID: "org", LedgerID: "led", MidazAccountID: "midaz", AccountAlias: "@loja_receivables",
		MDRRevenueAccountAlias: "@loja_receivables_mdr", Name: "Loja", Status: "ACTIVE", CreatedAt: created, UpdatedAt: created}, account)

	mock.ExpectQuery("SELECT").WillReturnRows(rows())

	_, err = NewPostgreSQLRepository(db).Find(context.Background(), "acc")
	require.ErrorIs(t, err, domain.ErrAccountNotFound)

	mock.ExpectQuery("SELECT").WillReturnError(errDown)

	_, err = NewPostgreSQLRepository(db).Find(context.Background(), "acc")
	require.ErrorIs(t, err, errDown)
}

// TestFindAll tests that the list is limited to a company, or to none.
func TestFindAll(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)

	mock.ExpectQuery(`IS NULL OR company_id = \$1::uuid ORDER BY created_at DESC`).WithArgs(company).WillReturnRows(rows([]driver.Value{
		"acc", "org", "led", "midaz", "mother", "@loja", "@loja_receivables", nil, "@fees", "", "Loja", "ACTIVE", created, created, company,
	}))

	accounts, err := NewPostgreSQLRepository(db).FindAll(context.Background(), company)
	require.NoError(t, err)
	require.Len(t, accounts, 1)
	assert.Equal(t, company, accounts[0].CompanyID)
	assert.Equal(t, "@loja", accounts[0].MotherAccountAlias)
	assert.Equal(t, "@fees", accounts[0].FeeAccountAlias)

	mock.ExpectQuery("FROM receivables_accounts").WithArgs(nil).WillReturnRows(rows())

	accounts, err = NewPostgreSQLRepository(db).FindAll(context.Background(), "")
	require.NoError(t, err)
	assert.Empty(t, accounts)
}
