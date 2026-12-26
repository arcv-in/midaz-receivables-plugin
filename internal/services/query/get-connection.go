package query

import (
	"context"
	"errors"

	libCommons "github.com/LerianStudio/lib-commons/v2/commons"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
)

// GetConnection returns a connection. One of another company does not exist for the caller, and an empty companyID reaches every one.
func (uc *UseCase) GetConnection(ctx context.Context, companyID, id string) (*domain.AcquirerConnection, error) {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "query.get_connection")
	defer span.End()

	conn, err := uc.ConnectionRepo.Find(ctx, id)
	if err != nil {
		return nil, err
	}

	_, err = uc.GetAccount(ctx, companyID, conn.ReceivablesAccountID)
	if errors.Is(err, domain.ErrAccountNotFound) {
		return nil, domain.ErrConnectionNotFound
	}

	if err != nil {
		return nil, err
	}

	return conn, nil
}
