package query

import (
	"context"
	"testing"

	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestGetSale tests a sale with its installments, and the failure of each reading.
func TestGetSale(t *testing.T) {
	uc, m := newUseCase(t)
	view := &domain.SaleView{ID: "sale", ConnectionID: "conn", NSU: "NSU1"}
	installments := []domain.Installment{{InstallmentNumber: 1}, {InstallmentNumber: 2}}

	m.sales.EXPECT().Find(whatever, companyA, "sale").Return(view, nil).Times(2)
	m.installments.EXPECT().FindBySale(whatever, "conn", "NSU1").Return(installments, nil)

	sale, err := uc.GetSale(context.Background(), companyA, "sale")
	require.NoError(t, err)
	assert.Equal(t, &domain.SaleDetail{SaleView: *view, Installments: installments}, sale)

	m.installments.EXPECT().FindBySale(whatever, "conn", "NSU1").Return(nil, errDown)

	_, err = uc.GetSale(context.Background(), companyA, "sale")
	require.ErrorIs(t, err, errDown)

	m.sales.EXPECT().Find(whatever, companyB, "sale").Return(nil, domain.ErrSaleNotFound)

	_, err = uc.GetSale(context.Background(), companyB, "sale")
	require.ErrorIs(t, err, domain.ErrSaleNotFound)
}
