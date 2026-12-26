package query

import (
	"context"

	libCommons "github.com/LerianStudio/lib-commons/v2/commons"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
)

// GetLossesReport sums the sales undone by month, connection and reason, with the fees lost.
func (uc *UseCase) GetLossesReport(ctx context.Context, filter domain.SalesReportFilter) ([]domain.LossSlice, error) {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "query.get_losses_report")
	defer span.End()

	return uc.SaleRepo.SumLosses(ctx, filter)
}
