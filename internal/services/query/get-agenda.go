package query

import (
	"context"

	libCommons "github.com/LerianStudio/lib-commons/v2/commons"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
)

// GetAgenda returns what is still to be paid, by day and connection. An empty connectionID covers all of them.
func (uc *UseCase) GetAgenda(ctx context.Context, companyID, connectionID string) ([]domain.AgendaEntry, error) {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "query.get_agenda")
	defer span.End()

	return uc.InstallmentRepo.FindAgenda(ctx, companyID, connectionID)
}
