package query

import (
	"context"
	"testing"

	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
)

// TestGetCalendar tests that the filter reaches the repository whole.
func TestGetCalendar(t *testing.T) {
	acquirer, status := domain.AcquirerSumUp, domain.InstallmentStatusPendingSettlement
	filter := domain.CalendarFilter{CompanyID: companyA, ReceivablesAccountID: "acc", Acquirer: &acquirer, Status: &status}

	lists(t, func(m *mocks, found []domain.Installment, err error) {
		m.installments.EXPECT().FindCalendar(whatever, filter).Return(found, err)
	}, func(uc *UseCase) ([]domain.Installment, error) { return uc.GetCalendar(context.Background(), filter) })
}
