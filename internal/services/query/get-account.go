package query

import (
	"context"

	libCommons "github.com/LerianStudio/lib-commons/v2/commons"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
)

// GetAccount returns an account. One of another company does not exist for the caller, and an empty companyID reaches every one.
func (uc *UseCase) GetAccount(ctx context.Context, companyID, id string) (*domain.ReceivablesAccount, error) {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "query.get_account")
	defer span.End()

	account, err := uc.AccountRepo.Find(ctx, id)
	if err != nil {
		return nil, err
	}

	if companyID != "" && account.CompanyID != companyID {
		return nil, domain.ErrAccountNotFound
	}

	return account, nil
}
