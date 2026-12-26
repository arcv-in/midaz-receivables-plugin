package query

import (
	"context"
	"testing"

	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
)

// TestGetSalesReport tests the report of the sales.
func TestGetSalesReport(t *testing.T) {
	filter := domain.SalesReportFilter{CompanyID: companyA}

	lists(t, func(m *mocks, found []domain.SalesSlice, err error) {
		m.sales.EXPECT().SumByKind(whatever, filter).Return(found, err)
	}, func(uc *UseCase) ([]domain.SalesSlice, error) { return uc.GetSalesReport(context.Background(), filter) })
}
