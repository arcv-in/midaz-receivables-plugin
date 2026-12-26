package query

import (
	"context"
	"testing"

	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
)

// TestGetConnections tests the connections of an account.
func TestGetConnections(t *testing.T) {
	lists(t, func(m *mocks, found []domain.AcquirerConnection, err error) {
		m.connections.EXPECT().FindByAccount(whatever, "acc").Return(found, err)
	}, func(uc *UseCase) ([]domain.AcquirerConnection, error) {
		return uc.GetConnections(context.Background(), "acc")
	})
}
