package query

import (
	"context"
	"testing"

	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
)

// TestGetLossesReport tests the report of the losses.
func TestGetLossesReport(t *testing.T) {
	filter := domain.SalesReportFilter{CompanyID: companyA}

	lists(t, func(m *mocks, found []domain.LossSlice, err error) {
		m.sales.EXPECT().SumLosses(whatever, filter).Return(found, err)
	}, func(uc *UseCase) ([]domain.LossSlice, error) { return uc.GetLossesReport(context.Background(), filter) })
}
