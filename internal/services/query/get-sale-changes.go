package query

import (
	"context"

	libCommons "github.com/LerianStudio/lib-commons/v2/commons"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
)

// GetSaleChanges returns the sales of every company that changed after a position, oldest change first.
func (uc *UseCase) GetSaleChanges(ctx context.Context, cursor domain.SaleChangeCursor, limit int) ([]domain.SaleChange, error) {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "query.get_sale_changes")
	defer span.End()

	return uc.SaleRepo.FindChanges(ctx, cursor, limit)
}
