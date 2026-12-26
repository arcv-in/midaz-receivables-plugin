package command

import (
	"context"
	"errors"
	"testing"

	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// webhook receives an event of this provider in a SumUp connection.
func webhook(t *testing.T, event *domain.WebhookEvent, parseErr error) (*UseCase, *mocks, func() (*WebhookResult, error)) {
	t.Helper()

	uc, m := newUseCase(t)
	uc.Providers.Register(&fakeProvider{acquirer: domain.AcquirerSumUp, event: event, parseErr: parseErr})
	m.connections.EXPECT().Find(whatever, "conn").Return(connected(t, uc, oldCredentials), nil).AnyTimes()

	return uc, m, func() (*WebhookResult, error) {
		return uc.ReceiveWebhook(context.Background(), ReceiveWebhookInput{Acquirer: domain.AcquirerSumUp, ConnectionID: "conn"})
	}
}

// TestReceiveWebhook_Sale tests that the sale of an event is booked in the connection of the route.
func TestReceiveWebhook_Sale(t *testing.T) {
	sale := oneInstallmentSale("A")
	_, m, receive := webhook(t, &domain.WebhookEvent{Type: domain.WebhookEventSaleCreated, Sale: &sale}, nil)

	var ingested []string
	m.books(&ingested)

	result, err := receive()
	require.NoError(t, err)
	assert.Equal(t, &WebhookResult{Status: "processed", Event: domain.WebhookEventSaleCreated}, result)
	assert.Equal(t, []string{"A"}, ingested)
	assert.Equal(t, "conn", sale.ConnectionID)
	assert.Equal(t, "acc", sale.ReceivablesAccountID)
}

// TestReceiveWebhook_WithoutSale tests an event that brings nothing to book.
func TestReceiveWebhook_WithoutSale(t *testing.T) {
	_, _, receive := webhook(t, &domain.WebhookEvent{Type: domain.WebhookEventIgnored}, nil)

	result, err := receive()
	require.NoError(t, err)
	assert.Equal(t, &WebhookResult{Status: "processed", Event: domain.WebhookEventIgnored}, result)
}

// TestReceiveWebhook_SaleUndone tests that a cancellation and a chargeback undo the sale, and never book it.
func TestReceiveWebhook_SaleUndone(t *testing.T) {
	for event, status := range map[string]domain.InstallmentStatus{
		domain.WebhookEventSaleCancelled: domain.InstallmentStatusCancelled,
		domain.WebhookEventChargeback:    domain.InstallmentStatusChargeback,
	} {
		_, m, receive := webhook(t, &domain.WebhookEvent{Type: event, Sale: &domain.Sale{NSU: "A"}}, nil)
		m.installments.EXPECT().FindBySale(whatever, "conn", "A").
			Return([]domain.Installment{{ID: "inst", InstallmentNumber: 1, Status: domain.InstallmentStatusReconciled}}, nil)
		m.installments.EXPECT().MarkReversed(whatever, "inst", whatever).DoAndReturn(func(_ context.Context, _ string, r domain.InstallmentReversal) error {
			assert.Equal(t, status, r.Status)
			assert.Equal(t, "SUMUP webhook ("+event+")", r.Reason)

			return nil
		})

		result, err := receive()
		require.NoError(t, err)
		require.Len(t, *result.Installments, 1)
		assert.Equal(t, status, (*result.Installments)[0].Status)
	}
}

// TestReceiveWebhook_UndoneBeforeBooked tests that there is nothing to undo in a sale that never came.
func TestReceiveWebhook_UndoneBeforeBooked(t *testing.T) {
	_, m, receive := webhook(t, &domain.WebhookEvent{Type: domain.WebhookEventChargeback, Sale: &domain.Sale{NSU: "A"}}, nil)
	m.installments.EXPECT().FindBySale(whatever, "conn", "A")

	result, err := receive()
	require.NoError(t, err)
	assert.Equal(t, &WebhookResult{Status: "ignored", Event: domain.WebhookEventChargeback, Reason: "sale not booked"}, result)

	m.installments.EXPECT().FindBySale(whatever, "conn", "A").Return(nil, errDown)

	_, err = receive()
	require.ErrorIs(t, err, errDown)
}

// TestReceiveWebhook_Refusals tests webhooks that are not for the connection, or that nobody can prove who sent.
func TestReceiveWebhook_Refusals(t *testing.T) {
	uc, m, receive := webhook(t, nil, domain.ErrWebhookUnauthorized)

	_, err := receive()
	require.ErrorIs(t, err, domain.ErrWebhookUnauthorized)

	uc.Providers.Register(&fakeProvider{acquirer: domain.AcquirerSumUp, parseErr: errors.New("bad body")})

	var refusal *domain.Error

	_, err = receive()
	require.ErrorAs(t, err, &refusal)
	assert.Equal(t, domain.Invalid("failed parsing webhook: bad body"), refusal)

	uc.Encryptor = brokenEncryptor{}
	_, err = receive()
	require.ErrorIs(t, err, errDown)

	inactive := &domain.AcquirerConnection{AcquirerType: domain.AcquirerSumUp, Status: domain.ConnectionStatusInactive}
	other := &domain.AcquirerConnection{AcquirerType: domain.AcquirerPagBank, Status: domain.ConnectionStatusActive}

	for _, tc := range []struct {
		conn      *domain.AcquirerConnection
		err, want error
	}{
		{nil, domain.ErrConnectionNotFound, ErrWebhookConnectionNotFound},
		{nil, errDown, errDown},
		{inactive, nil, ErrWebhookConnectionNotFound},
		{other, nil, ErrWebhookConnectionNotFound}, // the scheme of one acquirer never opens the connection of another
	} {
		m.connections.EXPECT().Find(whatever, "other").Return(tc.conn, tc.err)

		_, err := uc.ReceiveWebhook(context.Background(), ReceiveWebhookInput{Acquirer: domain.AcquirerSumUp, ConnectionID: "other"})
		require.ErrorIs(t, err, tc.want)
	}
}

// TestReceiveWebhook_Failures tests that the acquirer is told to send the event again.
func TestReceiveWebhook_Failures(t *testing.T) {
	sale := oneInstallmentSale("A")
	uc, m, receive := webhook(t, &domain.WebhookEvent{Type: domain.WebhookEventSaleCreated, Sale: &sale}, nil)
	m.accounts.EXPECT().Find(whatever, "acc").Return(nil, errDown)

	_, err := receive()
	require.ErrorIs(t, err, errDown)

	sale.FeeMissing = true

	uc.Providers.Register(&completingProvider{err: errDown,
		fakeProvider: fakeProvider{acquirer: domain.AcquirerSumUp, event: &domain.WebhookEvent{Type: domain.WebhookEventSaleCreated, Sale: &sale}}})

	_, err = receive()
	require.ErrorIs(t, err, errDown)

	uc, m = newUseCase(t)
	m.connections.EXPECT().Find(whatever, "conn").Return(connected(t, uc, oldCredentials), nil)

	_, err = uc.ReceiveWebhook(context.Background(), ReceiveWebhookInput{Acquirer: domain.AcquirerSumUp, ConnectionID: "conn"})
	require.ErrorContains(t, err, "SUMUP") // nobody registered
}
