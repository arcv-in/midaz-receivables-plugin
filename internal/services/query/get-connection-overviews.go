package query

import (
	"context"

	libCommons "github.com/LerianStudio/lib-commons/v2/commons"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
)

// GetConnectionOverviews returns the connections of a company with what each one still has to pay.
func (uc *UseCase) GetConnectionOverviews(ctx context.Context, companyID string) ([]domain.ConnectionOverview, error) {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "query.get_connection_overviews")
	defer span.End()

	return uc.ConnectionRepo.FindOverviews(ctx, companyID)
}
