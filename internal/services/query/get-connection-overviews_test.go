package query

import (
	"context"
	"testing"

	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
)

// TestGetConnectionOverviews tests the connections of a company with their totals.
func TestGetConnectionOverviews(t *testing.T) {
	lists(t, func(m *mocks, found []domain.ConnectionOverview, err error) {
		m.connections.EXPECT().FindOverviews(whatever, companyA).Return(found, err)
	}, func(uc *UseCase) ([]domain.ConnectionOverview, error) {
		return uc.GetConnectionOverviews(context.Background(), companyA)
	})
}
