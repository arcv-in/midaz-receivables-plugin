package query

import (
	"context"
	"testing"

	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
)

// TestGetConnectionsToSync tests the connections of the worker.
func TestGetConnectionsToSync(t *testing.T) {
	lists(t, func(m *mocks, found []domain.AcquirerConnection, err error) {
		m.connections.EXPECT().FindActive(whatever).Return(found, err)
	}, func(uc *UseCase) ([]domain.AcquirerConnection, error) {
		return uc.GetConnectionsToSync(context.Background())
	})
}
