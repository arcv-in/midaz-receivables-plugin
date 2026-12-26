package command

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// syncState is what was stored after a slice or at the end.
type syncState struct {
	status string
	err    *string
	until  time.Time
}

// synced prepares a connection of this provider, and records what is stored about its syncs.
func synced(t *testing.T, last *time.Time, provider *fakeProvider) (*UseCase, *mocks, *domain.AcquirerConnection, *[]syncState) {
	t.Helper()

	uc, m := newUseCase(t)
	uc.Providers.Register(provider)

	conn := connected(t, uc, domain.ConnectionCredentials{APIKey: "k"})
	conn.AcquirerType, conn.LastSyncAt = provider.acquirer, last
	m.connections.EXPECT().Find(whatever, "conn").Return(conn, nil).AnyTimes()

	states := &[]syncState{}
	m.connections.EXPECT().UpdateSyncState(whatever, "conn", whatever, whatever, whatever).AnyTimes().
		DoAndReturn(func(_ context.Context, _, status string, syncErr *string, until time.Time) error {
			*states = append(*states, syncState{status, syncErr, until})
			return nil
		})

	return uc, m, conn, states
}

// inCall is an acquirer that has these sales only in one of the calls.
func inCall(call int, sales ...domain.Sale) func(int) ([]domain.Sale, error) {
	return func(n int) ([]domain.Sale, error) {
		if n == call {
			return sales, nil
		}

		return nil, nil
	}
}

// TestSyncSales_FirstRun tests that the first sync goes back day by day, and skips what is already booked.
func TestSyncSales_FirstRun(t *testing.T) {
	provider := &fakeProvider{acquirer: domain.AcquirerSumUp, sales: inCall(1, oneInstallmentSale("NEW-1"), oneInstallmentSale("OLD-1"))}
	uc, m, _, states := synced(t, nil, provider)

	m.installments.EXPECT().Find(whatever, ref("conn", "NEW-1", 1)).Return(nil, domain.ErrInstallmentNotFound)
	m.installments.EXPECT().Find(whatever, ref("conn", "OLD-1", 1)).Return(&domain.Installment{MidazReceivableTxID: ptr("tx-old")}, nil)

	var ingested []string
	m.books(&ingested)

	result, err := uc.SyncSales(context.Background(), "conn")
	require.NoError(t, err)

	require.Len(t, provider.calls, 3, "3 days of backfill in slices of 24h")
	assert.Equal(t, fixedNow.Add(-72*time.Hour), provider.calls[0].StartDate)
	assert.Equal(t, fixedNow.Add(-48*time.Hour), provider.calls[0].EndDate)
	assert.Equal(t, fixedNow, provider.calls[2].EndDate)
	assert.Equal(t, 50, provider.calls[0].Limit)

	assert.Equal(t, []string{"NEW-1"}, ingested)
	assert.Equal(t, SyncStatusSuccess, result.Status)
	assert.Equal(t, []int{2, 1, 1}, []int{result.Fetched, result.Ingested, result.Skipped})
	assert.Equal(t, syncState{SyncStatusSuccess, nil, fixedNow}, (*states)[len(*states)-1])
}

// TestSyncSales_Incremental tests that the next syncs start one overlap before the last one.
func TestSyncSales_Incremental(t *testing.T) {
	last := fixedNow.Add(-2 * time.Hour)
	provider := &fakeProvider{acquirer: domain.AcquirerSumUp}
	uc, _, _, _ := synced(t, &last, provider)

	_, err := uc.SyncSales(context.Background(), "conn")
	require.NoError(t, err)

	require.Len(t, provider.calls, 2)
	assert.Equal(t, last.Add(-24*time.Hour), provider.calls[0].StartDate)
	assert.Equal(t, fixedNow, provider.calls[1].EndDate)
}

// TestSyncSales_ClockBehind tests a last sync in the future, which leaves an empty window.
func TestSyncSales_ClockBehind(t *testing.T) {
	last := fixedNow.Add(48 * time.Hour)
	provider := &fakeProvider{acquirer: domain.AcquirerSumUp}
	uc, _, _, _ := synced(t, &last, provider)

	_, err := uc.SyncSales(context.Background(), "conn")
	require.NoError(t, err)
	require.Len(t, provider.calls, 1)
	assert.Equal(t, provider.calls[0].StartDate, provider.calls[0].EndDate)
}

// TestSyncSales_FailedSale tests that the watermark stays before the slice of a sale that failed, so that the next sync tries it again.
func TestSyncSales_FailedSale(t *testing.T) {
	provider := &fakeProvider{acquirer: domain.AcquirerSumUp, sales: inCall(1, oneInstallmentSale("BAD-1"), oneInstallmentSale(" "))}
	uc, m, _, states := synced(t, nil, provider)

	m.installments.EXPECT().Find(whatever, ref("conn", "BAD-1", 1)).Return(nil, domain.ErrInstallmentNotFound)
	m.accounts.EXPECT().Find(whatever, "acc").Return(nil, errors.New("database down"))

	result, err := uc.SyncSales(context.Background(), "conn")
	require.Error(t, err)
	assert.Equal(t, SyncStatusError, result.Status)
	assert.Contains(t, result.Error, "database down")
	require.Len(t, result.Failed, 2)
	assert.Equal(t, "BAD-1", result.Failed[0].NSU)
	assert.Equal(t, "sale has no NSU", result.Failed[1].Error)
	assert.Len(t, provider.calls, 2, "stops at the failed slice")

	final := (*states)[len(*states)-1]
	assert.Equal(t, SyncStatusError, final.status)
	assert.Equal(t, fixedNow.Add(-48*time.Hour), final.until, "the end of the first slice, which went well")

	for _, state := range *states {
		assert.NotEqual(t, SyncStatusSuccess, state.status)
	}
}

// TestSyncSales_AcquirerDown tests that a first sync that fails asks for the same days again.
func TestSyncSales_AcquirerDown(t *testing.T) {
	uc, _, _, states := synced(t, nil, &fakeProvider{acquirer: domain.AcquirerSumUp, sales: func(int) ([]domain.Sale, error) { return nil, errors.New("HTTP 503") }})

	result, err := uc.SyncSales(context.Background(), "conn")
	require.ErrorContains(t, err, "HTTP 503")
	assert.Equal(t, SyncStatusError, result.Status)

	// The next sync starts one overlap before what is stored: at the same day.
	require.Len(t, *states, 1)
	assert.Equal(t, fixedNow.Add(-72*time.Hour).Add(24*time.Hour), (*states)[0].until)
}

// TestSyncSales_DayNotReady tests a day the acquirer has not closed: what it has is booked, and the watermark waits for the rest.
func TestSyncSales_DayNotReady(t *testing.T) {
	last := fixedNow.Add(-24 * time.Hour)
	provider := &fakeProvider{acquirer: domain.AcquirerPagBank, sales: func(int) ([]domain.Sale, error) {
		sale := oneInstallmentSale("A")
		sale.Acquirer = "" // it is the one of the connection

		return []domain.Sale{sale}, domain.ErrSalesNotReady
	}}
	uc, m, _, states := synced(t, &last, provider)
	m.installments.EXPECT().Find(whatever, domain.ReceivableRef{ConnectionID: "conn", Acquirer: domain.AcquirerPagBank, NSU: "A", InstallmentNumber: 1}).
		Return(nil, domain.ErrInstallmentNotFound)

	var ingested []string
	m.books(&ingested)

	_, err := uc.SyncSales(context.Background(), "conn")
	require.NoError(t, err)
	assert.Equal(t, []string{"A"}, ingested)
	assert.Len(t, provider.calls, 1)
	assert.Equal(t, []syncState{{SyncStatusSuccess, nil, last}}, *states)
}

// TestSyncSales_CompletesOnlyNewSales tests that the acquirer is not asked again about a sale already booked.
func TestSyncSales_CompletesOnlyNewSales(t *testing.T) {
	booked, halfBooked, fresh := oneInstallmentSale("OLD"), oneInstallmentSale("HALF"), oneInstallmentSale("NEW")
	booked.FeeMissing, halfBooked.FeeMissing, fresh.FeeMissing = true, true, true

	uc, m, _, _ := synced(t, ptr(fixedNow), &fakeProvider{acquirer: domain.AcquirerPagBank})
	provider := &completingProvider{fakeProvider: fakeProvider{acquirer: domain.AcquirerPagBank, sales: inCall(0, booked, halfBooked, fresh)}}
	uc.Providers.Register(provider)

	m.installments.EXPECT().Find(whatever, ref("conn", "OLD", 1)).Return(&domain.Installment{MidazReceivableTxID: ptr("tx")}, nil)
	m.installments.EXPECT().Find(whatever, ref("conn", "HALF", 1)).Return(&domain.Installment{}, nil)
	m.installments.EXPECT().Find(whatever, ref("conn", "NEW", 1)).Return(nil, domain.ErrInstallmentNotFound)

	var ingested []string
	m.books(&ingested)

	_, err := uc.SyncSales(context.Background(), "conn")
	require.NoError(t, err)
	assert.Equal(t, []string{"HALF", "NEW"}, provider.completed)
	assert.Equal(t, []string{"HALF", "NEW"}, ingested)
}

// TestSyncSales_FailuresOfASale tests the acquirer failing to complete a sale, and the database failing to say whether it is booked.
func TestSyncSales_FailuresOfASale(t *testing.T) {
	incomplete, unknown := oneInstallmentSale("INCOMPLETE"), oneInstallmentSale("UNKNOWN")
	incomplete.FeeMissing = true

	uc, m, _, _ := synced(t, ptr(fixedNow), &fakeProvider{acquirer: domain.AcquirerPagBank})
	uc.Providers.Register(&completingProvider{fakeProvider: fakeProvider{acquirer: domain.AcquirerPagBank, sales: inCall(0, incomplete, unknown)}, err: errDown})

	m.installments.EXPECT().Find(whatever, ref("conn", "INCOMPLETE", 1)).Return(nil, domain.ErrInstallmentNotFound)
	m.installments.EXPECT().Find(whatever, ref("conn", "UNKNOWN", 1)).Return(nil, errDown)

	result, err := uc.SyncSales(context.Background(), "conn")
	require.Error(t, err)
	assert.Equal(t, []SaleSyncFailure{{"INCOMPLETE", errDown.Error()}, {"UNKNOWN", "checking installment 1: " + errDown.Error()}}, result.Failed)
}

// TestSyncSales_Refusals tests connections that can not be synced.
func TestSyncSales_Refusals(t *testing.T) {
	uc, m, conn, states := synced(t, nil, &fakeProvider{acquirer: domain.AcquirerSumUp})
	m.connections.EXPECT().Find(whatever, "missing").Return(nil, domain.ErrConnectionNotFound)

	_, err := uc.SyncSales(context.Background(), "missing")
	require.ErrorIs(t, err, domain.ErrConnectionNotFound)

	uc.running.Store("conn", true)

	_, err = uc.SyncSales(context.Background(), "conn")
	require.ErrorIs(t, err, ErrSyncAlreadyRunning)
	uc.running.Delete("conn")

	conn.Status = domain.ConnectionStatusInactive
	_, err = uc.SyncSales(context.Background(), "conn")
	require.ErrorIs(t, err, ErrConnectionInactive)
	assert.Empty(t, *states)

	conn.Status, conn.AgreedRates = domain.ConnectionStatusActive, nil
	_, err = uc.SyncSales(context.Background(), "conn")
	require.ErrorIs(t, err, domain.ErrNoAgreedRates)
	assert.Equal(t, SyncStatusError, (*states)[0].status)

	conn.AgreedRates, conn.AcquirerType = testRates, domain.AcquirerAditum
	_, err = uc.SyncSales(context.Background(), "conn")
	require.ErrorContains(t, err, "ADITUM")

	uc.Encryptor = brokenEncryptor{}
	_, err = uc.SyncSales(context.Background(), "conn")
	require.ErrorIs(t, err, errDown)
}

// TestSyncSales_Stopped tests that a sync that is stopped still stores where it was, and says when it could not.
func TestSyncSales_Stopped(t *testing.T) {
	uc, m := newUseCase(t)
	provider := &fakeProvider{acquirer: domain.AcquirerSumUp}
	uc.Providers.Register(provider)
	m.connections.EXPECT().Find(whatever, "conn").Return(connected(t, uc, domain.ConnectionCredentials{APIKey: "k"}), nil)
	m.connections.EXPECT().UpdateSyncState(whatever, "conn", SyncStatusError, whatever, whatever).
		DoAndReturn(func(ctx context.Context, _, _ string, _ *string, _ time.Time) error {
			assert.NoError(t, ctx.Err())
			return errDown
		})

	ctx, stop := context.WithCancel(context.Background())
	stop()

	result, err := uc.SyncSales(ctx, "conn")
	require.ErrorIs(t, err, context.Canceled)
	assert.Contains(t, result.Error, "failed saving sync state: connection refused")
	assert.Empty(t, provider.calls)
}
