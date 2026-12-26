package in

import (
	"strings"
	"testing"

	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
	"github.com/stretchr/testify/assert"
	"go.uber.org/mock/gomock"
)

// TestGetInstallments tests the code the reconciler settles by, and the filters.
func TestGetInstallments(t *testing.T) {
	s := ready(t)
	s.installments.EXPECT().FindCalendar(whatever, gomock.Cond(func(f domain.CalendarFilter) bool {
		return f.CompanyID == companyA && f.ReceivablesAccountID == accountB && f.ConnectionID == connectionA && *f.Acquirer == domain.AcquirerSumUp &&
			*f.Status == domain.InstallmentStatusOverdue && f.StartDate.Day() == 1 && f.EndDate.Day() == 31 && f.Limit == 10 && f.Offset == 20
	})).Return([]domain.Installment{hundred(1)}, nil)

	status, body := s.person("GET", "/v1/installments?accountId="+accountB+"&connectionId="+connectionA+
		"&acquirer=sumup&status=overdue&from=2026-12-01&to=2026-12-31&limit=10&offset=20", "")
	assert.Equal(t, 200, status)
	assert.Contains(t, body, `"receivableCode":"REC-SUMUP-NSU1-1@`+strings.ReplaceAll(connectionA, "-", "")+`"`)
	assert.Contains(t, body, `"count":1`)

	s.installments.EXPECT().FindCalendar(whatever, whatever).Return(nil, errDown)

	status, _ = s.person("GET", "/v1/installments", "")
	assert.Equal(t, 500, status)

	for _, q := range []string{"accountId=1", "connectionId=1", "status=PAID", "from=x", "to=x"} {
		refuses(t, 400, "GET", map[string]string{"/v1/installments?" + q: ""})
	}
}

// TestSettleDeposit tests that the status tells the reconciler whether to repeat the request or to decide again.
func TestSettleDeposit(t *testing.T) {
	const (
		path = "/v1/internal/settlements"
		body = `{"bankTransactionId":"BANK-1","reconciliationId":"rec_1","items":[{"receivableCode":"REC-SUMUP-NSU1-1"}]}`
	)

	inst := hundred(1)

	s := ready(t)
	s.installments.EXPECT().Find(whatever, whatever).Return(&inst, nil).Times(2)
	s.midaz.EXPECT().PostMultiSourceTransaction(whatever, "org", "led", whatever).Return("MIDAZ-1", nil)
	s.installments.EXPECT().MarkReconciled(whatever, "inst", "MIDAZ-1", "rec_1", whatever)
	s.openFinance.EXPECT().MarkTransactionProcessed(whatever, "BANK-1", "MIDAZ-1")

	status, answer := s.service("POST", path, body)
	assert.Equal(t, 200, status)
	assert.JSONEq(t, `{"status":"settled","bankTransactionId":"BANK-1","reconciliationId":"rec_1","receivablesCount":1,
		"settlement":{"midazTransactionId":"MIDAZ-1","alreadySettled":false}}`, answer)

	s.midaz.EXPECT().PostMultiSourceTransaction(whatever, "org", "led", whatever).Return("", assert.AnError)

	status, _ = s.service("POST", path, body)
	assert.Equal(t, 502, status)

	s.installments.EXPECT().Find(whatever, whatever).Return(nil, domain.ErrInstallmentNotFound)

	status, _ = s.service("POST", path, body)
	assert.Equal(t, 409, status)

	for _, body := range []string{"{", `{"items":[{}]}`, `{"bankTransactionId":"BANK-1"}`} {
		status, _ = s.service("POST", path, body)
		assert.Equal(t, 400, status, body)
	}
}
