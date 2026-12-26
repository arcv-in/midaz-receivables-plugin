package query

import (
	"context"

	libCommons "github.com/LerianStudio/lib-commons/v2/commons"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
)

// GetConnectionsToSync returns the connections of every company that are synced on their own.
func (uc *UseCase) GetConnectionsToSync(ctx context.Context) ([]domain.AcquirerConnection, error) {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "query.get_connections_to_sync")
	defer span.End()

	return uc.ConnectionRepo.FindActive(ctx)
}
