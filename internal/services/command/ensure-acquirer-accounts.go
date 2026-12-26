package command

import (
	"context"
	"fmt"

	libCommons "github.com/LerianStudio/lib-commons/v2/commons"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
)

// EnsureAcquirerAccounts ensures the internal acquirer liquidity accounts (@acquirer_<name>) exist in Midaz.
// The external counterpart (@external/BRL) is created by Midaz itself and is never provisioned here.
func (uc *UseCase) EnsureAcquirerAccounts(ctx context.Context) error {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "command.ensure_acquirer_accounts")
	defer span.End()

	for _, acquirer := range []domain.AcquirerType{domain.AcquirerSumUp, domain.AcquirerPagBank, domain.AcquirerAditum} {
		if _, err := uc.MidazRepo.EnsureAcquirerInternalAccount(ctx, uc.Options.OrganizationID, uc.Options.LedgerID, acquirer); err != nil {
			return fmt.Errorf("ensure_acquirer_accounts: failed ensuring internal account for %s: %w", acquirer, err)
		}
	}

	return nil
}
