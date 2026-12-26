package query

import (
	"context"

	libCommons "github.com/LerianStudio/lib-commons/v2/commons"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
)

// GetSalesReport sums the sales by month, connection and kind, with the fee charged and the agreed one.
func (uc *UseCase) GetSalesReport(ctx context.Context, filter domain.SalesReportFilter) ([]domain.SalesSlice, error) {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "query.get_sales_report")
	defer span.End()

	return uc.SaleRepo.SumByKind(ctx, filter)
}
