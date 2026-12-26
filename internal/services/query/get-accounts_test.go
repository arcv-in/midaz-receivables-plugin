package query

import (
	"context"
	"testing"

	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
)

// TestGetAccounts tests the accounts of a company.
func TestGetAccounts(t *testing.T) {
	lists(t, func(m *mocks, found []domain.ReceivablesAccount, err error) {
		m.accounts.EXPECT().FindAll(whatever, companyA).Return(found, err)
	}, func(uc *UseCase) ([]domain.ReceivablesAccount, error) {
		return uc.GetAccounts(context.Background(), companyA)
	})
}
