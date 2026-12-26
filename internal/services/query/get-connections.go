package query

import (
	"context"

	libCommons "github.com/LerianStudio/lib-commons/v2/commons"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
)

// GetConnections returns the connections of an account, the newest first.
func (uc *UseCase) GetConnections(ctx context.Context, accountID string) ([]domain.AcquirerConnection, error) {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "query.get_connections")
	defer span.End()

	return uc.ConnectionRepo.FindByAccount(ctx, accountID)
}
