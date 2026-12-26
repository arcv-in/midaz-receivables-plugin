package query

import (
	"context"
	"testing"

	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
)

// TestGetSaleChanges tests the sales that changed after a position.
func TestGetSaleChanges(t *testing.T) {
	cursor := domain.SaleChangeCursor{AfterID: "sale"}

	lists(t, func(m *mocks, found []domain.SaleChange, err error) {
		m.sales.EXPECT().FindChanges(whatever, cursor, 10).Return(found, err)
	}, func(uc *UseCase) ([]domain.SaleChange, error) {
		return uc.GetSaleChanges(context.Background(), cursor, 10)
	})
}
