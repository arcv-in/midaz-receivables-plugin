package query

import (
	"errors"
	"testing"

	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/postgres/account"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/postgres/connection"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/postgres/installment"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/postgres/sale"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

const (
	companyA = "aaaaaaaa-0000-4000-8000-000000000001"
	companyB = "bbbbbbbb-0000-4000-8000-000000000001"
)

var (
	errDown  = errors.New("connection refused")
	whatever = gomock.Any()
)

// mocks are the repositories behind a use case.
type mocks struct {
	accounts     *account.MockRepository
	connections  *connection.MockRepository
	sales        *sale.MockRepository
	installments *installment.MockRepository
}

func newUseCase(t *testing.T) (*UseCase, *mocks) {
	t.Helper()

	ctrl := gomock.NewController(t)
	m := &mocks{
		accounts: account.NewMockRepository(ctrl), connections: connection.NewMockRepository(ctrl),
		sales: sale.NewMockRepository(ctrl), installments: installment.NewMockRepository(ctrl),
	}

	return &UseCase{AccountRepo: m.accounts, ConnectionRepo: m.connections, SaleRepo: m.sales, InstallmentRepo: m.installments}, m
}

// lists tests that a query passes on what the repository answers, and its failure.
func lists[T any](t *testing.T, expect func(m *mocks, found []T, err error), get func(uc *UseCase) ([]T, error)) {
	t.Helper()

	for _, want := range []error{nil, errDown} {
		uc, m := newUseCase(t)
		found := make([]T, 1)
		expect(m, found, want)

		got, err := get(uc)
		require.ErrorIs(t, err, want)
		assert.Equal(t, found, got)
	}
}
