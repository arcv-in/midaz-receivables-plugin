package command

import (
	"context"
	"testing"

	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
)

// TestEnsureAcquirerAccounts tests that each acquirer has its account.
func TestEnsureAcquirerAccounts(t *testing.T) {
	testSteps(t, func(_ *UseCase, m *mocks) []step {
		ensures := func(acquirer domain.AcquirerType) step {
			return func(err error) {
				m.midaz.EXPECT().EnsureAcquirerInternalAccount(whatever, "org", "led", acquirer).Return("", err)
			}
		}

		return []step{ensures(domain.AcquirerSumUp), ensures(domain.AcquirerPagBank), ensures(domain.AcquirerAditum)}
	}, func(uc *UseCase) error { return uc.EnsureAcquirerAccounts(context.Background()) })
}
