package in

import (
	"bytes"
	"context"
	"fmt"
	"mime/multipart"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

const pixRates = `[{"paymentMethod":"PIX","installmentsFrom":1,"installmentsTo":1,"rate":"0.99"}]`

// TestCreateConnection tests that the connection goes to the account of the address, and that its key is never answered.
func TestCreateConnection(t *testing.T) {
	path := "/v1/accounts/receivables/" + accountA + "/connections"
	body := `{"receivablesAccountId":"` + accountB + `","acquirer":"SUMUP","credentials":{"api_key":"new-key"},"agreedRates":` + pixRates + `}`

	s := ready(t)
	s.acquirer.EXPECT().ValidateCredentials(whatever, whatever)
	s.connections.EXPECT().FindByAccount(whatever, accountA)
	s.connections.EXPECT().Create(whatever, gomock.Cond(func(c *domain.AcquirerConnection) bool { return c.ReceivablesAccountID == accountA }))

	status, answer := s.person("POST", path, body)
	assert.Equal(t, 201, status)
	assert.NotContains(t, answer, "new-key")
	assert.NotContains(t, answer, "credentials")

	s.acquirer.EXPECT().ValidateCredentials(whatever, whatever).Return(assert.AnError)

	status, answer = s.person("POST", path, body)
	assert.Equal(t, 422, status)
	assert.Contains(t, answer, assert.AnError.Error())

	refuses(t, 400, "POST", map[string]string{path: "{"})
}

// TestGetConnections tests the connections of an account.
func TestGetConnections(t *testing.T) {
	path := "/v1/accounts/receivables/" + accountA + "/connections"

	s := ready(t)
	s.connections.EXPECT().FindByAccount(whatever, accountA).Return([]domain.AcquirerConnection{{ID: connectionA, CredentialsEncrypted: "sealed"}}, nil)

	status, body := s.person("GET", path, "")
	assert.Equal(t, 200, status)
	assert.Contains(t, body, connectionA)
	assert.NotContains(t, body, "sealed")

	s.connections.EXPECT().FindByAccount(whatever, accountA).Return(nil, errDown)

	status, _ = s.person("GET", path, "")
	assert.Equal(t, 500, status)
}

// TestGetOverviews tests that the list is limited to the company.
func TestGetOverviews(t *testing.T) {
	s := ready(t)
	s.connections.EXPECT().FindOverviews(whatever, companyA).Return([]domain.ConnectionOverview{{}}, nil)
	s.connections.EXPECT().FindOverviews(whatever, "").Return([]domain.ConnectionOverview{{}, {}}, nil)

	_, body := s.person("GET", "/v1/connections", "")
	assert.Contains(t, body, `"count":1`)

	_, body = s.service("GET", "/v1/connections", "")
	assert.Contains(t, body, `"count":2`)

	s.connections.EXPECT().FindOverviews(whatever, companyA).Return(nil, errDown)

	status, _ := s.person("GET", "/v1/connections", "")
	assert.Equal(t, 500, status)
}

// TestReplaceSecret tests a key the acquirer accepts, and one it does not.
func TestReplaceSecret(t *testing.T) {
	path := "/v1/connections/" + connectionA + "/secret"

	s := ready(t)
	s.acquirer.EXPECT().ValidateCredentials(whatever, whatever)
	s.connections.EXPECT().UpdateCredentials(whatever, connectionA, whatever, domain.ConnectionStatusActive)

	status, _ := s.person("PUT", path, `{"secret":"new-key"}`)
	assert.Equal(t, 204, status)

	s.acquirer.EXPECT().ValidateCredentials(whatever, whatever).Return(assert.AnError)

	status, _ = s.person("PUT", path, `{"secret":"new-key"}`)
	assert.Equal(t, 422, status)

	refuses(t, 400, "PUT", map[string]string{path: "{"})
}

// TestDisconnect tests that the caller learns when the key was not erased.
func TestDisconnect(t *testing.T) {
	s := ready(t)
	s.connections.EXPECT().UpdateCredentials(whatever, connectionA, whatever, domain.ConnectionStatusInactive).Return(domain.ErrConnectionNotFound)

	status, _ := s.person("DELETE", "/v1/connections/"+connectionA, "")
	assert.Equal(t, 404, status)
}

// TestReplaceAgreedRates tests that the table is required, and that a rate above 100% is refused.
func TestReplaceAgreedRates(t *testing.T) {
	path := "/v1/connections/" + connectionA + "/rates"

	s := ready(t)
	s.connections.EXPECT().UpdateAgreedRates(whatever, connectionA, whatever).DoAndReturn(func(_ context.Context, _ string, rates []domain.AgreedRate) error {
		require.Len(t, rates, 1)
		assert.Equal(t, "2.89", rates[0].Rate.String())

		return nil
	})

	rate := func(value string) string {
		return `{"rates":[{"cardBrand":"visa","paymentMethod":"CREDIT_CARD","installmentsFrom":1,"installmentsTo":1,"rate":"` + value + `"}]}`
	}

	status, _ := s.person("PUT", path, rate("2.89"))
	assert.Equal(t, 204, status)

	for _, body := range []string{rate("120"), `{"rates":[]}`, "{"} {
		refuses(t, 400, "PUT", map[string]string{path: body})
	}
}

// TestReplaceReversalRule tests that both answers are required.
func TestReplaceReversalRule(t *testing.T) {
	path := "/v1/connections/" + connectionA + "/reversal-rule"

	s := ready(t)
	s.connections.EXPECT().UpdateReversalRule(whatever, connectionA, domain.ReversalRule{Cancellation: domain.FeeReturnAlways, Chargeback: domain.FeeReturnNever})

	status, _ := s.person("PUT", path, `{"cancellation":"ALWAYS","chargeback":"NEVER"}`)
	assert.Equal(t, 204, status)

	for _, body := range []string{`{"cancellation":"ALWAYS"}`, "{"} {
		refuses(t, 400, "PUT", map[string]string{path: body})
	}
}

// TestSyncSales tests what the screen shows of a sync, also when it stops halfway.
func TestSyncSales(t *testing.T) {
	path := "/v1/connections/" + connectionA + "/sync"

	s := ready(t)
	s.connections.EXPECT().UpdateSyncState(whatever, connectionA, whatever, whatever, whatever).AnyTimes()
	s.acquirer.EXPECT().FetchSales(whatever, whatever, whatever)

	status, body := s.person("POST", path, "")
	assert.Equal(t, 200, status)
	assert.JSONEq(t, `{"status":"success","connection_id":"`+connectionA+`","sales_fetched":0,"sales_ingested":0,"sales_skipped":0,
		"window_start":"2026-12-19T11:00:00Z","window_end":"2026-12-19T12:00:00Z","last_sync_at":"2026-12-19T12:00:00Z"}`, body)

	s.acquirer.EXPECT().FetchSales(whatever, whatever, whatever).Return(nil, fmt.Errorf("HTTP 503"))

	status, body = s.person("POST", path, "")
	assert.Equal(t, 502, status)
	assert.Contains(t, body, "HTTP 503")
	assert.Contains(t, body, `"status":"ERROR"`)

	status, body = s.service("POST", "/v1/connections/"+broken+"/sync", "")
	assert.Equal(t, 500, status)
	assert.NotContains(t, body, "result")
}

// aditum prepares an Aditum connection, which takes files.
func aditum(t *testing.T) (*server, string) {
	t.Helper()

	const id = "ffffffff-0000-4000-8000-000000000003"

	s := ready(t)
	credentials, err := s.encryptor.Encrypt([]byte(`{"token":"t"}`))
	require.NoError(t, err)

	s.aditum = &domain.AcquirerConnection{ID: id, ReceivablesAccountID: accountA, AcquirerType: domain.AcquirerAditum, Status: domain.ConnectionStatusActive,
		CredentialsEncrypted: credentials}

	return s, "/v1/connections/" + id + "/edi"
}

// ediFile has one sale of R$ 50 in a single installment, or half of one in two.
func ediFile(count int) string {
	return fmt.Sprintf("A000000020260320120000000042\nCV%-15s%-12s2026032014300012026042011%011d%011d%011d%-19s01%02d%-12s%011d%011d%011d001001234000123456780%-12s001\n",
		"12345678000195", "777", 5000*count, 150*count, 4850*count, "411111******1111", count, "777", 5000, 150, 4850, "AUTH1")
}

// TestImportEdi tests the file as the body and as a form, and that the caller learns which records failed.
func TestImportEdi(t *testing.T) {
	s, path := aditum(t)
	s.installments.EXPECT().Find(whatever, whatever).Return(&domain.Installment{ConnectionID: s.aditum.ID, GrossAmount: hundred(1).GrossAmount,
		ExpectedSettlementDate: time.Now()}, nil).Times(2)

	status, body := s.person("POST", path, ediFile(1))
	assert.Equal(t, 200, status, body)
	assert.Contains(t, body, `"fileName":"upload"`)
	assert.Contains(t, body, `"movementId":"000042"`)

	var form bytes.Buffer

	writer := multipart.NewWriter(&form)
	part, err := writer.CreateFormFile("file", "ArquivoDoDia.txt")
	require.NoError(t, err)

	_, err = part.Write([]byte(ediFile(1)))
	require.NoError(t, err)
	require.NoError(t, writer.Close())

	request := httptest.NewRequest("POST", path, &form)
	request.Header.Set("Content-Type", writer.FormDataContentType())
	request.Header.Set("Authorization", "Bearer "+internalToken)

	response, err := s.app.Test(request)
	require.NoError(t, err)

	defer response.Body.Close()

	var answer bytes.Buffer

	_, err = answer.ReadFrom(response.Body)
	require.NoError(t, err)
	assert.Equal(t, 200, response.StatusCode)
	assert.Contains(t, answer.String(), `"fileName":"ArquivoDoDia.txt"`)

	s.installments.EXPECT().Find(whatever, whatever).Return(nil, domain.ErrInstallmentNotFound)

	status, body = s.person("POST", path, ediFile(2))
	assert.Equal(t, 422, status)
	assert.Contains(t, body, `"connection_id":"`+s.aditum.ID+`"`)
	assert.Contains(t, body, "1 of 2 installments")

	status, body = s.person("POST", path, " \n")
	assert.Equal(t, 400, status)
	assert.JSONEq(t, `{"error":"empty EDI file"}`, body)
}
