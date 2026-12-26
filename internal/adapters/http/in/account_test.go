package in

import (
	"context"
	"testing"

	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
	"github.com/stretchr/testify/assert"
	"go.uber.org/mock/gomock"
)

// TestCreateAccount tests that the company comes from the gateway and never from the body, and that a refusal of Midaz can be read.
func TestCreateAccount(t *testing.T) {
	const body = `{"alias":"loja","name":"Loja","companyId":"` + companyA + `","organizationId":"org_1","ledgerId":"led_1"}`

	s := ready(t)
	s.midaz.EXPECT().CreateAccount(whatever, "org_1", "led_1", whatever, whatever, whatever, whatever, "").Return("id", nil).Times(3)
	s.accounts.EXPECT().Create(whatever, gomock.Cond(func(a *domain.ReceivablesAccount) bool { return a.CompanyID == "" }))

	status, answer := s.service("POST", "/v1/accounts/receivables", body)
	assert.Equal(t, 201, status)
	assert.Contains(t, answer, `"accountAlias":"@loja_receivables"`)

	status, _ = s.person("POST", "/v1/accounts/receivables", body)
	assert.Equal(t, 422, status, "a company has to say its mother account")

	s.midaz.EXPECT().CreateAccount(whatever, whatever, whatever, whatever, whatever, whatever, whatever, whatever).
		DoAndReturn(func(context.Context, string, string, string, string, string, *string, string) (string, error) {
			return "", assert.AnError
		})

	status, answer = s.service("POST", "/v1/accounts/receivables", body)
	assert.Equal(t, 422, status)
	assert.Contains(t, answer, assert.AnError.Error())

	refuses(t, 400, "POST", map[string]string{"/v1/accounts/receivables": "{"})
}

// TestGetAccounts tests that the list is limited to the company. The trailing slash is how the reconciler calls it.
func TestGetAccounts(t *testing.T) {
	s := ready(t)
	s.accounts.EXPECT().FindAll(whatever, companyA).Return([]domain.ReceivablesAccount{}, nil)
	s.accounts.EXPECT().FindAll(whatever, "").Return([]domain.ReceivablesAccount{{ID: accountB}}, nil)

	status, body := s.person("GET", "/v1/accounts/receivables", "")
	assert.Equal(t, 200, status)
	assert.Equal(t, "[]", body)

	// The header of the company means nothing without the token of the gateway.
	status, body = s.send("GET", "/v1/accounts/receivables/", "", bearer(internalToken, companyA))
	assert.Equal(t, 200, status)
	assert.Contains(t, body, accountB)

	s.accounts.EXPECT().FindAll(whatever, companyA).Return(nil, errDown)

	status, _ = s.person("GET", "/v1/accounts/receivables", "")
	assert.Equal(t, 500, status)
}

// TestGetAccount tests an account that does not exist, and the database failing.
func TestGetAccount(t *testing.T) {
	s := ready(t)

	status, body := s.service("GET", "/v1/accounts/receivables/"+missing, "")
	assert.Equal(t, 404, status)
	assert.JSONEq(t, `{"error":"receivables account not found"}`, body)

	status, _ = s.service("GET", "/v1/accounts/receivables/"+broken, "")
	assert.Equal(t, 500, status)
}

// TestGetCalendar tests the filters of an account. Days that are not days have always been ignored here.
func TestGetCalendar(t *testing.T) {
	path := "/v1/accounts/receivables/" + accountA + "/calendar"

	s := ready(t)
	s.installments.EXPECT().FindCalendar(whatever, gomock.Cond(func(f domain.CalendarFilter) bool {
		return f.ReceivablesAccountID == accountA && *f.Acquirer == domain.AcquirerSumUp && *f.Status == domain.InstallmentStatusOverdue &&
			f.StartDate.Format("2006-01-02") == "2026-12-01" && f.EndDate == nil && f.Limit == 10 && f.Offset == 20
	})).Return([]domain.Installment{hundred(1)}, nil)

	status, body := s.person("GET", path+"?acquirer=sumup&status=overdue&start_date=2026-12-01&end_date=x&limit=10&offset=20", "")
	assert.Equal(t, 200, status)
	assert.Contains(t, body, `"nsu":"NSU1"`)

	s.installments.EXPECT().FindCalendar(whatever, whatever).Return(nil, errDown)

	status, _ = s.person("GET", path, "")
	assert.Equal(t, 500, status)

	refuses(t, 400, "GET", map[string]string{path + "?status=PAID": ""})
}
