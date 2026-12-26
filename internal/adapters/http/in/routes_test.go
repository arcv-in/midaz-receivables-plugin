package in

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	libLog "github.com/LerianStudio/lib-commons/v2/commons/log"
	libOpentelemetry "github.com/LerianStudio/lib-commons/v2/commons/opentelemetry"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/http/out/midaz"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/http/out/openfinance"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/postgres/account"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/postgres/connection"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/postgres/installment"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/postgres/sale"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/providers"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/crypto"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/services/command"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/services/query"
	"github.com/gofiber/fiber/v2"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

const (
	gatewayToken  = "gateway-token"
	internalToken = "internal-token"

	companyA = "aaaaaaaa-0000-4000-8000-000000000001"
	companyB = "bbbbbbbb-0000-4000-8000-000000000001"

	accountA   = "aaaaaaaa-0000-4000-8000-000000000002"
	accountB   = "bbbbbbbb-0000-4000-8000-000000000002"
	accountOld = "cccccccc-0000-4000-8000-000000000002" // created before companies existed

	connectionA = "aaaaaaaa-0000-4000-8000-000000000003"
	connectionB = "bbbbbbbb-0000-4000-8000-000000000003"

	saleA   = "aaaaaaaa-0000-4000-8000-000000000009"
	missing = "dddddddd-0000-4000-8000-000000000009"
	broken  = "eeeeeeee-0000-4000-8000-000000000009" // the database fails when it looks for this one
)

var (
	whatever = gomock.Any()
	errDown  = errors.New("connection refused: password=secret")
)

// server is the app over mocks, with one account and one connection for each company.
type server struct {
	*testing.T
	app          *fiber.App
	accounts     *account.MockRepository
	connections  *connection.MockRepository
	sales        *sale.MockRepository
	installments *installment.MockRepository
	midaz        *midaz.MockRepository
	openFinance  *openfinance.MockRepository
	acquirer     *providers.MockAcquirerProvider // plays SumUp
	encryptor    crypto.Encryptor
	aditum       *domain.AcquirerConnection // one more connection of company A, when a test needs it
}

func newServer(t *testing.T, tokens Tokens) *server {
	t.Helper()

	ctrl := gomock.NewController(t)
	s := &server{T: t,
		accounts: account.NewMockRepository(ctrl), connections: connection.NewMockRepository(ctrl), sales: sale.NewMockRepository(ctrl),
		installments: installment.NewMockRepository(ctrl), midaz: midaz.NewMockRepository(ctrl), openFinance: openfinance.NewMockRepository(ctrl),
		acquirer: providers.NewMockAcquirerProvider(ctrl),
	}

	var err error

	s.encryptor, err = crypto.NewGCMEncryptor("0123456789abcdef0123456789abcdef")
	require.NoError(t, err)

	credentials, err := s.encryptor.Encrypt([]byte(`{"api_key":"key"}`))
	require.NoError(t, err)

	owners := map[string]string{accountA: companyA, accountB: companyB, accountOld: ""}
	s.accounts.EXPECT().Find(whatever, whatever).AnyTimes().DoAndReturn(func(_ context.Context, id string) (*domain.ReceivablesAccount, error) {
		if company, ok := owners[id]; ok {
			return &domain.ReceivablesAccount{ID: id, CompanyID: company, AccountAlias: "@loja_receivables"}, nil
		}

		if id == broken {
			return nil, errDown
		}

		return nil, domain.ErrAccountNotFound
	})

	// A connection of the account without company has the id of the account.
	connected := map[string]string{connectionA: accountA, connectionB: accountB, accountOld: accountOld}
	s.connections.EXPECT().Find(whatever, whatever).AnyTimes().DoAndReturn(func(_ context.Context, id string) (*domain.AcquirerConnection, error) {
		if account, ok := connected[id]; ok {
			return &domain.AcquirerConnection{ID: id, ReceivablesAccountID: account, AcquirerType: domain.AcquirerSumUp, Status: domain.ConnectionStatusActive,
				CredentialsEncrypted: credentials, AgreedRates: []domain.AgreedRate{{PaymentMethod: "PIX", InstallmentsFrom: 1, InstallmentsTo: 1}}}, nil
		}

		if s.aditum != nil && id == s.aditum.ID {
			return s.aditum, nil
		}

		if id == broken {
			return nil, errDown
		}

		return nil, domain.ErrConnectionNotFound
	})

	s.acquirer.EXPECT().Type().Return(domain.AcquirerSumUp).AnyTimes()

	factory := providers.NewFactory()
	factory.Register(s.acquirer)

	commands := &command.UseCase{
		AccountRepo: s.accounts, ConnectionRepo: s.connections, SaleRepo: s.sales, InstallmentRepo: s.installments, MidazRepo: s.midaz,
		OpenFinanceRepo: s.openFinance, Providers: factory, Encryptor: s.encryptor,
		Options: command.Options{OrganizationID: "org", LedgerID: "led", SyncBackfill: time.Hour, SyncWindow: time.Hour},
		Now:     func() time.Time { return time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC) },
	}
	queries := &query.UseCase{AccountRepo: s.accounts, ConnectionRepo: s.connections, SaleRepo: s.sales, InstallmentRepo: s.installments}

	logger := &libLog.NoneLogger{}
	telemetry := libOpentelemetry.InitializeTelemetry(&libOpentelemetry.TelemetryConfig{LibraryName: "test", Logger: logger})
	telemetry.EnableTelemetry = true // the middleware works the same without a collector

	s.app = NewRouter(logger, telemetry, tokens, Handlers{
		Accounts:    &AccountHandler{Command: commands, Query: queries},
		Connections: &ConnectionHandler{Command: commands, Query: queries},
		Sales:       &SaleHandler{Command: commands, Query: queries},
		Settlements: &SettlementHandler{Command: commands, Query: queries},
		Webhooks:    &WebhookHandler{Command: commands},
		Manifest:    &ManifestHandler{PluginHost: "http://localhost:8082"},
	})

	return s
}

// ready is a server with both tokens.
func ready(t *testing.T) *server {
	t.Helper()
	return newServer(t, Tokens{Internal: internalToken, Gateway: gatewayToken})
}

// send makes a request with these headers and returns the status and the body.
func (s *server) send(method, path, body string, headers map[string]string) (int, string) {
	s.Helper()

	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")

	for name, value := range headers {
		request.Header.Set(name, value)
	}

	response, err := s.app.Test(request, -1)
	require.NoError(s, err)

	defer response.Body.Close()

	raw, err := io.ReadAll(response.Body)
	require.NoError(s, err)
	assert.NotEmpty(s, response.Header.Get(headerRequestID))
	assert.NotContains(s, string(raw), "password=secret")

	return response.StatusCode, string(raw)
}

func bearer(token, company string) map[string]string {
	return map[string]string{"Authorization": "Bearer " + token, headerCompanyID: company}
}

// person makes a request for company A, through the gateway.
func (s *server) person(method, path, body string) (int, string) {
	s.Helper()
	return s.send(method, path, body, bearer(gatewayToken, companyA))
}

// service makes a request as another service.
func (s *server) service(method, path, body string) (int, string) {
	s.Helper()
	return s.send(method, path, body, bearer(internalToken, ""))
}

// refuses tests that each of these requests of a person gets this status, before it reaches anything.
func refuses(t *testing.T, status int, method string, requests map[string]string) {
	t.Helper()

	for path, body := range requests {
		got, answer := ready(t).person(method, path, body)
		assert.Equal(t, status, got, "%s %s: %s", path, body, answer)
	}
}

func hundred(n int) domain.Installment {
	return domain.Installment{ID: "inst", ConnectionID: connectionA, ReceivablesAccountID: accountA, Acquirer: domain.AcquirerSumUp, NSU: "NSU1", InstallmentNumber: n,
		GrossAmount: decimal.NewFromInt(100), MDRFee: decimal.NewFromInt(3), NetAmount: decimal.NewFromInt(97), Status: domain.InstallmentStatusPendingSettlement}
}

// TestProbes tests the routes that need no token.
func TestProbes(t *testing.T) {
	s := ready(t)

	status, body := s.send("GET", "/health", "", nil)
	assert.Equal(t, 200, status)
	assert.JSONEq(t, `{"status":"healthy","app":"midaz-plugin-receivables"}`, body)

	status, body = s.send("GET", "/ready", "", nil)
	assert.Equal(t, 200, status)
	assert.JSONEq(t, `{"status":"ready"}`, body)

	status, body = s.send("GET", "/api/manifest", "", nil)
	assert.Equal(t, 200, status)

	var manifest struct {
		Name          string
		Category      string
		Configuration struct{ PluginHost string }
	}

	require.NoError(t, json.Unmarshal([]byte(body), &manifest))
	assert.Equal(t, "midaz-plugin-receivables", manifest.Name)
	assert.Equal(t, "reconciliation", manifest.Category)
	assert.Equal(t, "http://localhost:8082", manifest.Configuration.PluginHost)
}

// TestUnknownRoutes tests that who has no token does not learn which routes exist, and routes that no longer exist.
func TestUnknownRoutes(t *testing.T) {
	s := ready(t)

	status, _ := s.send("GET", "/v1/nothing", "", nil)
	assert.Equal(t, 401, status)

	for _, path := range []string{"/v1/nothing", "/v1/external-accounts", "/v1/webhooks/matcher"} {
		status, body := s.service("POST", path, "{}")
		assert.Equal(t, 404, status, path)
		assert.JSONEq(t, `{"error":"Not Found"}`, body)
	}
}

// TestCompanies tests that a person only reaches what is of the company, that another service reaches everything, and that nobody gets
// in without a token.
func TestCompanies(t *testing.T) {
	for _, r := range []struct {
		method, path string // %s is the account or the connection
		connection   bool
		own          int
	}{
		{"GET", "/v1/accounts/receivables/%s", false, 200},
		{"GET", "/v1/accounts/receivables/%s/connections", false, 200},
		{"GET", "/v1/accounts/receivables/%s/calendar", false, 200},
		{"POST", "/v1/accounts/receivables/%s/connections", false, 422}, // the rest refuse the empty body, or find no such sale: the
		{"PUT", "/v1/connections/%s/secret", true, 422},                 // request got past the company
		{"PUT", "/v1/connections/%s/rates", true, 400},
		{"PUT", "/v1/connections/%s/reversal-rule", true, 400},
		{"POST", "/v1/connections/%s/edi", true, 422},
		{"POST", "/v1/connections/%s/sync", true, 200},
		{"DELETE", "/v1/connections/%s", true, 204},
		{"POST", "/v1/connections/%s/sales/NSU1/cancel", true, 404},
		{"POST", "/v1/connections/%s/sales/NSU1/chargeback", true, 404},
		{"PUT", "/v1/connections/%s/sales/NSU1/fee-returned", true, 400},
	} {
		t.Run(r.method+" "+r.path, func(t *testing.T) {
			s := ready(t)
			s.connections.EXPECT().FindByAccount(whatever, whatever).Return([]domain.AcquirerConnection{}, nil).AnyTimes()
			s.connections.EXPECT().UpdateCredentials(whatever, whatever, whatever, whatever).AnyTimes()
			s.connections.EXPECT().UpdateSyncState(whatever, whatever, whatever, whatever, whatever).AnyTimes()
			s.installments.EXPECT().FindCalendar(whatever, whatever).Return([]domain.Installment{}, nil).AnyTimes()
			s.installments.EXPECT().FindBySale(whatever, whatever, whatever).AnyTimes()
			s.acquirer.EXPECT().FetchSales(whatever, whatever, whatever).AnyTimes()

			idA, idB := accountA, accountB
			if r.connection {
				idA, idB = connectionA, connectionB
			}

			at := func(id string) string { return strings.Replace(r.path, "%s", id, 1) }

			status, body := s.person(r.method, at(idA), "{}")
			assert.Equal(t, r.own, status, "own: "+body)

			for name, id := range map[string]string{"another company": idB, "account without company": accountOld, "missing": missing, "not a uuid": "1"} {
				status, _ = s.person(r.method, at(id), "{}")
				assert.Equal(t, 404, status, name)
			}

			status, _ = s.service(r.method, at(idB), "{}")
			assert.Equal(t, r.own, status, "a service sees every company")

			status, _ = s.send(r.method, at(idA), "{}", map[string]string{headerCompanyID: companyA})
			assert.Equal(t, 401, status, "no token")
		})
	}
}
