package command

import (
	"context"

	libCommons "github.com/LerianStudio/lib-commons/v2/commons"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
)

// ReplaceReversalRule stores when the acquirer gives the fee of an undone sale back.
func (uc *UseCase) ReplaceReversalRule(ctx context.Context, connectionID string, rule domain.ReversalRule) error {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "command.replace_reversal_rule")
	defer span.End()

	if err := rule.Validate(); err != nil {
		return domain.Invalid(err.Error())
	}

	return uc.ConnectionRepo.UpdateReversalRule(ctx, connectionID, rule)
}
