package command

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	libCommons "github.com/LerianStudio/lib-commons/v2/commons"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/providers"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
)

// Sync status values written to acquirer_connections.last_sync_status.
const (
	SyncStatusSuccess    = "SUCCESS"
	SyncStatusInProgress = "IN_PROGRESS"
	SyncStatusError      = "ERROR"
)

const saveSyncStateTimeout = 10 * time.Second

var (
	// ErrConnectionInactive is returned when the connection was disconnected.
	ErrConnectionInactive = &domain.Error{Kind: domain.KindUnprocessable, Message: "sync_acquirer_sales: connection is not active"}
	// ErrSyncAlreadyRunning is returned when the worker, or somebody else, is syncing the same connection.
	ErrSyncAlreadyRunning = &domain.Error{Kind: domain.KindConflict, Message: "sync_acquirer_sales: a sync is already running for this connection"}
)

// SyncWindow is a half-open time interval [Start, End) of sales requested from an acquirer.
type SyncWindow struct {
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
}

func (w SyncWindow) String() string {
	return w.Start.Format(time.RFC3339) + ".." + w.End.Format(time.RFC3339)
}

// SaleSyncFailure records a sale that could not be ingested.
type SaleSyncFailure struct {
	NSU   string `json:"nsu"`
	Error string `json:"error"`
}

// SyncSalesResult summarizes one sync run of a connection.
type SyncSalesResult struct {
	ConnectionID string            `json:"connectionId"`
	Status       string            `json:"status"`
	Window       SyncWindow        `json:"window"`
	SyncedUntil  *time.Time        `json:"syncedUntil,omitempty"`
	Fetched      int               `json:"fetched"`
	Ingested     int               `json:"ingested"`
	Skipped      int               `json:"skipped"` // already ingested and posted in Midaz
	Failed       []SaleSyncFailure `json:"failed,omitempty"`
	Error        string            `json:"error,omitempty"`
}

// SyncSales pulls sales from an acquirer for one connection over an incremental date window and ingests the
// ones not yet booked. It returns a result even when the sync fails, so callers can show what was done; the
// error says why it stopped.
//
// Watermark: acquirer_connections.last_sync_at is the end of the last window that was
// fully fetched AND fully ingested. It only moves forward on success, so a failed fetch
// or a failed ingestion makes the next run request the same window again. Each run starts
// Options.SyncOverlap before the watermark to catch sales the acquirer reports late,
// and the window is split into slices of Options.SyncWindow so a long outage is caught up
// slice by slice, with the watermark saved after each one.
func (uc *UseCase) SyncSales(ctx context.Context, connectionID string) (*SyncSalesResult, error) {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "command.sync_sales")
	defer span.End()

	if _, busy := uc.running.LoadOrStore(connectionID, true); busy {
		return nil, ErrSyncAlreadyRunning
	}
	defer uc.running.Delete(connectionID)

	conn, err := uc.ConnectionRepo.Find(ctx, connectionID)
	if err != nil {
		return nil, fmt.Errorf("sync_acquirer_sales: failed looking up connection %s: %w", connectionID, err)
	}

	if !conn.IsActive() {
		return nil, fmt.Errorf("%w: %s is %s", ErrConnectionInactive, conn.ID, conn.Status)
	}

	result := &SyncSalesResult{ConnectionID: conn.ID, Status: SyncStatusInProgress, Window: uc.syncWindow(conn), SyncedUntil: conn.LastSyncAt}

	if err := uc.syncConnection(ctx, conn, result); err != nil {
		err = fmt.Errorf("sync_acquirer_sales: %w", err)
		result.Status, result.Error = SyncStatusError, err.Error()
		uc.recordSync(ctx, conn, result)

		return result, err
	}

	result.Status = SyncStatusSuccess
	uc.recordSync(ctx, conn, result)

	return result, nil
}

// syncConnection goes slice by slice until the end of the window, or until the acquirer has nothing ready.
func (uc *UseCase) syncConnection(ctx context.Context, conn *domain.AcquirerConnection, result *SyncSalesResult) error {
	if len(conn.AgreedRates) == 0 {
		return domain.ErrNoAgreedRates
	}

	creds, err := uc.openCredentials(conn)
	if err != nil {
		return err
	}

	provider, err := uc.Providers.Get(conn.AcquirerType)
	if err != nil {
		return err
	}

	for _, slice := range splitWindow(result.Window, uc.Options.SyncWindow) {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("stopped before %s: %w", slice.Start.Format(time.RFC3339), err)
		}

		sales, err := provider.FetchSales(ctx, creds, domain.SalesFilter{StartDate: slice.Start, EndDate: slice.End, Limit: uc.Options.SyncPageSize})

		notReady := errors.Is(err, domain.ErrSalesNotReady)
		if err != nil && !notReady {
			return fmt.Errorf("fetching %s sales for %s: %w", conn.AcquirerType, slice, err)
		}

		// The watermark stays before the slice when a sale fails, so that the next run asks for it again.
		if err := uc.ingestSlice(ctx, conn, provider, creds, slice, sales, result); err != nil {
			return err
		}

		if notReady {
			return nil // the same: the next run asks for this slice again
		}

		syncedUntil := slice.End
		result.SyncedUntil = &syncedUntil
		uc.recordSync(ctx, conn, result)
	}

	return nil
}

// ingestSlice tries every sale, and then says how many failed.
func (uc *UseCase) ingestSlice(ctx context.Context, conn *domain.AcquirerConnection, provider providers.AcquirerProvider, creds *domain.ConnectionCredentials, slice SyncWindow, sales []domain.Sale, result *SyncSalesResult) error {
	result.Fetched += len(sales)

	var failed []SaleSyncFailure

	for i := range sales {
		ingested, err := uc.ingestIfNeeded(ctx, conn, provider, creds, &sales[i])

		switch {
		case err != nil:
			failed = append(failed, SaleSyncFailure{NSU: sales[i].NSU, Error: err.Error()})
		case ingested:
			result.Ingested++
		default:
			result.Skipped++
		}
	}

	if len(failed) == 0 {
		return nil
	}

	result.Failed = append(result.Failed, failed...)

	return fmt.Errorf("%d of %d sales failed to ingest for %s (first: NSU %s: %s)", len(failed), len(sales), slice, failed[0].NSU, failed[0].Error)
}

// ingestIfNeeded books a sale unless every one of its installments is already stored
// with a Midaz receivable transaction. It returns true when the sale was ingested.
func (uc *UseCase) ingestIfNeeded(ctx context.Context, conn *domain.AcquirerConnection, provider providers.AcquirerProvider, creds *domain.ConnectionCredentials, sale *domain.Sale) (bool, error) {
	if strings.TrimSpace(sale.NSU) == "" {
		return false, errors.New("sale has no NSU")
	}

	sale.ConnectionID = conn.ID
	sale.ReceivablesAccountID = conn.ReceivablesAccountID

	if sale.Acquirer == "" {
		sale.Acquirer = conn.AcquirerType
	}

	posted, err := uc.allPosted(ctx, sale)
	if err != nil || posted {
		return false, err
	}

	if err := completeSale(ctx, provider, creds, sale); err != nil {
		return false, err
	}

	if err := uc.IngestSale(ctx, sale); err != nil {
		return false, err
	}

	return true, nil
}

// completeSale asks the acquirer for what its listing or webhook left out of the sale, if anything.
func completeSale(ctx context.Context, provider providers.AcquirerProvider, creds *domain.ConnectionCredentials, sale *domain.Sale) error {
	completer, ok := provider.(providers.SaleCompleter)
	if !ok || !sale.FeeMissing {
		return nil
	}

	return completer.CompleteSale(ctx, creds, sale)
}

func (uc *UseCase) allPosted(ctx context.Context, sale *domain.Sale) (bool, error) {
	for _, inst := range sale.Installments {
		stored, err := uc.InstallmentRepo.Find(ctx, domain.ReceivableRef{
			ConnectionID: sale.ConnectionID, Acquirer: sale.Acquirer, NSU: sale.NSU, InstallmentNumber: inst.InstallmentNumber,
		})
		if errors.Is(err, domain.ErrInstallmentNotFound) {
			return false, nil
		}

		if err != nil {
			return false, fmt.Errorf("checking installment %d: %w", inst.InstallmentNumber, err)
		}

		if !hasTxID(stored.MidazReceivableTxID) {
			return false, nil
		}
	}

	return len(sale.Installments) > 0, nil
}

// recordSync persists the watermark and status. A failure to save is folded into the
// result so it is not lost, but does not stop the sync.
func (uc *UseCase) recordSync(ctx context.Context, conn *domain.AcquirerConnection, result *SyncSalesResult) {
	var syncErr *string

	if result.Error != "" {
		message := result.Error
		syncErr = &message
	}

	// Never synced and nothing succeeded: the next run starts one overlap before the watermark, so this
	// makes it request the same window again, instead of one that starts earlier after each failure.
	watermark := result.Window.Start.Add(uc.Options.SyncOverlap)
	if result.SyncedUntil != nil {
		watermark = *result.SyncedUntil
	}

	// A context that survives the cancellation of the sync itself, so that a timeout is recorded.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), saveSyncStateTimeout)
	defer cancel()

	if err := uc.ConnectionRepo.UpdateSyncState(ctx, conn.ID, result.Status, syncErr, watermark); err != nil {
		if result.Error != "" {
			result.Error += "; "
		}

		result.Error += fmt.Sprintf("failed saving sync state: %v", err)
	}
}

// syncWindow goes from one overlap before the watermark until now. In the first sync, it goes back to the backfill.
func (uc *UseCase) syncWindow(conn *domain.AcquirerConnection) SyncWindow {
	now := uc.Now()

	start := now.Add(-uc.Options.SyncBackfill)
	if conn.LastSyncAt != nil && !conn.LastSyncAt.IsZero() {
		start = conn.LastSyncAt.UTC().Add(-uc.Options.SyncOverlap)
	}

	if start.After(now) {
		start = now
	}

	return SyncWindow{Start: start, End: now}
}

// splitWindow cuts [Start, End) into consecutive slices of at most size.
func splitWindow(w SyncWindow, size time.Duration) []SyncWindow {
	if !w.End.After(w.Start) {
		return []SyncWindow{w}
	}

	var slices []SyncWindow

	for start := w.Start; start.Before(w.End); start = start.Add(size) {
		end := start.Add(size)
		if end.After(w.End) {
			end = w.End
		}

		slices = append(slices, SyncWindow{Start: start, End: end})
	}

	return slices
}
