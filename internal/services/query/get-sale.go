package query

import (
	"context"

	libCommons "github.com/LerianStudio/lib-commons/v2/commons"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
)

// GetSale returns a sale of a company with its installments. An empty companyID reaches every one.
func (uc *UseCase) GetSale(ctx context.Context, companyID, id string) (*domain.SaleDetail, error) {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "query.get_sale")
	defer span.End()

	sale, err := uc.SaleRepo.Find(ctx, companyID, id)
	if err != nil {
		return nil, err
	}

	installments, err := uc.InstallmentRepo.FindBySale(ctx, sale.ConnectionID, sale.NSU)
	if err != nil {
		return nil, err
	}

	return &domain.SaleDetail{SaleView: *sale, Installments: installments}, nil
}
