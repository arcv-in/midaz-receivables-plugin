package query

import (
	"context"

	libCommons "github.com/LerianStudio/lib-commons/v2/commons"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
)

// GetCalendar returns the installments of a filter, the first to be paid first.
func (uc *UseCase) GetCalendar(ctx context.Context, filter domain.CalendarFilter) ([]domain.Installment, error) {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "query.get_calendar")
	defer span.End()

	return uc.InstallmentRepo.FindCalendar(ctx, filter)
}
