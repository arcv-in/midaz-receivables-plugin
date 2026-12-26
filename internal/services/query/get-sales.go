package query

import (
	"context"

	libCommons "github.com/LerianStudio/lib-commons/v2/commons"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
)

// GetSales returns one page of sales, newest first, and the totals of the filter.
func (uc *UseCase) GetSales(ctx context.Context, filter domain.SaleListFilter) ([]domain.SaleView, *domain.SalesTotals, error) {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "query.get_sales")
	defer span.End()

	return uc.SaleRepo.FindAll(ctx, filter)
}
