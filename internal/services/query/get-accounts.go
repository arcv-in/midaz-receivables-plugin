package query

import (
	"context"

	libCommons "github.com/LerianStudio/lib-commons/v2/commons"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
)

// GetAccounts returns the accounts of a company, or every account when companyID is empty.
func (uc *UseCase) GetAccounts(ctx context.Context, companyID string) ([]domain.ReceivablesAccount, error) {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "query.get_accounts")
	defer span.End()

	return uc.AccountRepo.FindAll(ctx, companyID)
}
