package query

import (
	"context"
	"testing"

	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
)

// TestGetAgenda tests the days in which one connection pays.
func TestGetAgenda(t *testing.T) {
	lists(t, func(m *mocks, found []domain.AgendaEntry, err error) {
		m.installments.EXPECT().FindAgenda(whatever, companyA, "conn").Return(found, err)
	}, func(uc *UseCase) ([]domain.AgendaEntry, error) {
		return uc.GetAgenda(context.Background(), companyA, "conn")
	})
}
