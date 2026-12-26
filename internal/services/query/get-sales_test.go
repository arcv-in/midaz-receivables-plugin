package query

import (
	"context"
	"testing"

	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestGetSales tests a page with the totals of the filter.
func TestGetSales(t *testing.T) {
	uc, m := newUseCase(t)
	filter := domain.SaleListFilter{CompanyID: companyA, NSU: "98"}
	m.sales.EXPECT().FindAll(whatever, filter).Return([]domain.SaleView{{ID: "sale"}}, &domain.SalesTotals{Count: 7}, nil)

	sales, totals, err := uc.GetSales(context.Background(), filter)
	require.NoError(t, err)
	assert.Len(t, sales, 1)
	assert.Equal(t, 7, totals.Count)
}
