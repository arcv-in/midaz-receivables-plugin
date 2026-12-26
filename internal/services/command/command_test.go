package command

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/http/out/midaz"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/http/out/openfinance"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/postgres/account"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/postgres/connection"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/postgres/installment"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/postgres/sale"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/providers"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/crypto"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

var (
	errDown  = errors.New("connection refused")
	whatever = gomock.Any()
	fixedNow = time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)

	// testRates covers debit only, so a credit sale without fee cannot be estimated.
	testRates = []domain.AgreedRate{{CardBrand: "visa", PaymentMethod: "DEBIT_CARD", InstallmentsFrom: 1, InstallmentsTo: 1, Rate: money("1.49")}}
)

// mocks are the repositories behind a use case.
type mocks struct {
	accounts     *account.MockRepository
	connections  *connection.MockRepository
	sales        *sale.MockRepository
	installments *installment.MockRepository
	midaz        *midaz.MockRepository
	openFinance  *openfinance.MockRepository
}

func newUseCase(t *testing.T) (*UseCase, *mocks) {
	t.Helper()

	ctrl := gomock.NewController(t)
	m := &mocks{
		accounts:     account.NewMockRepository(ctrl),
		connections:  connection.NewMockRepository(ctrl),
		sales:        sale.NewMockRepository(ctrl),
		installments: installment.NewMockRepository(ctrl),
		midaz:        midaz.NewMockRepository(ctrl),
		openFinance:  openfinance.NewMockRepository(ctrl),
	}

	encryptor, err := crypto.NewGCMEncryptor("0123456789abcdef0123456789abcdef")
	require.NoError(t, err)

	return &UseCase{
		AccountRepo: m.accounts, ConnectionRepo: m.connections, SaleRepo: m.sales, InstallmentRepo: m.installments,
		MidazRepo: m.midaz, OpenFinanceRepo: m.openFinance, Providers: providers.NewFactory(), Encryptor: encryptor,
		Options: Options{
			OrganizationID: "org", LedgerID: "led",
			SyncBackfill: 72 * time.Hour, SyncOverlap: 24 * time.Hour, SyncWindow: 24 * time.Hour, SyncPageSize: 50,
		},
		Now: func() time.Time { return fixedNow },
	}, m
}

// step expects one call to a repository, which answers with the given error.
type step func(err error)

// testSteps runs an operation once with every call going well and once for the failure of each of them: what comes after it must
// not be called, and the failure must reach the caller.
func testSteps(t *testing.T, stepsOf func(uc *UseCase, m *mocks) []step, run func(uc *UseCase) error) {
	t.Helper()

	uc, m := newUseCase(t)
	steps := stepsOf(uc, m)

	for _, expect := range steps {
		expect(nil)
	}

	require.NoError(t, run(uc))

	for failed := range steps {
		uc, m := newUseCase(t)
		steps := stepsOf(uc, m)

		for _, expect := range steps[:failed] {
			expect(nil)
		}

		steps[failed](errDown)
		assert.ErrorIs(t, run(uc), errDown, "failure of step %d", failed)
	}
}

// fakeProvider is an acquirer that accepts some keys and records the windows it was asked for.
type fakeProvider struct {
	acquirer domain.AcquirerType
	keys     []string // empty accepts any
	calls    []domain.SalesFilter
	sales    func(call int) ([]domain.Sale, error)
	event    *domain.WebhookEvent
	parseErr error
}

func (p *fakeProvider) Type() domain.AcquirerType { return p.acquirer }

func (p *fakeProvider) ValidateCredentials(_ context.Context, creds *domain.ConnectionCredentials) error {
	for _, key := range p.keys {
		if creds.APIKey == key {
			return nil
		}
	}

	if len(p.keys) == 0 {
		return nil
	}

	return errors.New("key refused")
}

func (p *fakeProvider) FetchSales(_ context.Context, _ *domain.ConnectionCredentials, filter domain.SalesFilter) ([]domain.Sale, error) {
	p.calls = append(p.calls, filter)
	if p.sales == nil {
		return nil, nil
	}

	return p.sales(len(p.calls) - 1)
}

func (p *fakeProvider) FetchPayoutSchedule(context.Context, *domain.ConnectionCredentials, domain.PayoutFilter) ([]domain.PayoutSchedule, error) {
	return nil, nil
}

func (p *fakeProvider) ParseWebhook(context.Context, *domain.ConnectionCredentials, map[string]string, []byte) (*domain.WebhookEvent, error) {
	return p.event, p.parseErr
}

// completingProvider is an acquirer whose listing leaves the fee out.
type completingProvider struct {
	fakeProvider
	completed []string
	err       error
}

func (p *completingProvider) CompleteSale(_ context.Context, _ *domain.ConnectionCredentials, sale *domain.Sale) error {
	p.completed = append(p.completed, sale.NSU)
	sale.FeeMissing = false

	return p.err
}

// brokenEncryptor opens nothing, or only seals nothing.
type brokenEncryptor struct{ opens crypto.Encryptor }

func (e brokenEncryptor) Encrypt([]byte) (string, error) { return "", errDown }

func (e brokenEncryptor) Decrypt(sealed string) ([]byte, error) {
	if e.opens == nil {
		return nil, errDown
	}

	return e.opens.Decrypt(sealed)
}

// connected is an active SumUp connection with these credentials.
func connected(t *testing.T, uc *UseCase, creds domain.ConnectionCredentials) *domain.AcquirerConnection {
	t.Helper()

	sealed, err := uc.sealCredentials(creds)
	require.NoError(t, err)

	return &domain.AcquirerConnection{ID: "conn", ReceivablesAccountID: "acc", AcquirerType: domain.AcquirerSumUp, Status: domain.ConnectionStatusActive,
		CredentialsEncrypted: sealed, AgreedRates: testRates}
}

// books lets sales be ingested, and records which ones. They come back from the database as already posted in Midaz.
func (m *mocks) books(ingested *[]string) {
	m.accounts.EXPECT().Find(whatever, "acc").Return(&domain.ReceivablesAccount{ID: "acc"}, nil).AnyTimes()
	m.sales.EXPECT().Save(whatever, whatever).AnyTimes().DoAndReturn(func(_ context.Context, sale *domain.Sale) error {
		*ingested = append(*ingested, sale.NSU)

		for i := range sale.Installments {
			sale.Installments[i].MidazReceivableTxID = ptr("tx")
		}

		return nil
	})
}

func oneInstallmentSale(nsu string) domain.Sale {
	return domain.Sale{
		Acquirer:          domain.AcquirerSumUp,
		NSU:               nsu,
		GrossAmount:       decimal.NewFromInt(100),
		InstallmentsCount: 1,
		Installments:      []domain.Installment{{InstallmentNumber: 1, GrossAmount: decimal.NewFromInt(100)}},
	}
}

func ref(connectionID, nsu string, number int) domain.ReceivableRef {
	return domain.ReceivableRef{ConnectionID: connectionID, Acquirer: domain.AcquirerSumUp, NSU: nsu, InstallmentNumber: number}
}

func money(s string) decimal.Decimal { return decimal.RequireFromString(s) }

func ptr[T any](value T) *T { return &value }

// TestCredentials tests credentials that can not be opened or sealed.
func TestCredentials(t *testing.T) {
	uc, _ := newUseCase(t)

	sealed, err := uc.Encryptor.Encrypt([]byte("not json"))
	require.NoError(t, err)

	_, err = uc.openCredentials(&domain.AcquirerConnection{ID: "conn", CredentialsEncrypted: sealed})
	require.ErrorContains(t, err, "failed parsing credentials of connection conn")

	_, err = uc.openCredentials(&domain.AcquirerConnection{ID: "conn", CredentialsEncrypted: "?"})
	require.ErrorContains(t, err, "failed decrypting credentials of connection conn")

	_, err = uc.sealCredentials(domain.ConnectionCredentials{AdditionalProperties: map[string]any{"x": make(chan int)}})

	var unsupported *json.UnsupportedTypeError
	require.ErrorAs(t, err, &unsupported)
}
