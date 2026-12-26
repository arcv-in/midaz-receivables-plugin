package command

import (
	"context"

	libCommons "github.com/LerianStudio/lib-commons/v2/commons"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
)

// ReplaceAgreedRates stores the table of rates the merchant agreed with the acquirer, replacing the old one.
func (uc *UseCase) ReplaceAgreedRates(ctx context.Context, connectionID string, rates []domain.AgreedRate) error {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "command.replace_agreed_rates")
	defer span.End()

	if err := domain.ValidateAgreedRates(rates); err != nil {
		return domain.Invalid(err.Error())
	}

	return uc.ConnectionRepo.UpdateAgreedRates(ctx, connectionID, rates)
}
