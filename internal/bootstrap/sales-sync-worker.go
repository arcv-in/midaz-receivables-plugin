package bootstrap

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	libCommons "github.com/LerianStudio/lib-commons/v2/commons"
	libLog "github.com/LerianStudio/lib-commons/v2/commons/log"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/services/command"
)

const (
	defaultTick         = time.Minute
	defaultSyncInterval = time.Hour
	defaultSyncTimeout  = 15 * time.Minute

	inboxProcessed = "processed"
	inboxFailed    = "failed"
)

// connectionsToSync is the part of the queries the worker needs.
type connectionsToSync interface {
	GetConnectionsToSync(ctx context.Context) ([]domain.AcquirerConnection, error)
}

// salesSource is the part of the commands the worker needs.
type salesSource interface {
	SyncSales(ctx context.Context, connectionID string) (*command.SyncSalesResult, error)
	ImportEdi(ctx context.Context, connectionID, fileName string, file io.Reader) (*command.EdiImportResult, error)
}

// WorkerOptions say when the worker works. What is not positive gets a default.
type WorkerOptions struct {
	Tick     time.Duration // how often it looks for connections that are due
	Interval time.Duration // between two syncs of a connection that does not say its own
	Timeout  time.Duration // of the sync of one connection
	InboxDir string        // of the Aditum EDI files; empty disables it
}

// SalesSyncWorker pulls sales from every active connection with auto-sync enabled, each on
// its own interval (acquirer_connections.sync_interval_minutes), and imports Aditum EDI
// files dropped in the inbox directory.
//
// It syncs connections one after the other, so one connection never runs twice at the same
// time inside this process. Running several replicas of the plugin would sync the same
// connection more than once; ingestion skips sales already booked, but replicas should still
// run with SALES_SYNC_ENABLED=false on all but one instance.
type SalesSyncWorker struct {
	queries  connectionsToSync
	commands salesSource
	options  WorkerOptions
	logger   libLog.Logger
	now      func() time.Time

	lastAttempt map[string]time.Time
}

// NewSalesSyncWorker returns a worker that is not running yet.
func NewSalesSyncWorker(queries connectionsToSync, commands salesSource, options WorkerOptions, logger libLog.Logger) *SalesSyncWorker {
	if options.Tick <= 0 {
		options.Tick = defaultTick
	}

	if options.Interval <= 0 {
		options.Interval = defaultSyncInterval
	}

	if options.Timeout <= 0 {
		options.Timeout = defaultSyncTimeout
	}

	return &SalesSyncWorker{
		queries: queries, commands: commands, options: options, logger: logger,
		now:         func() time.Time { return time.Now().UTC() },
		lastAttempt: make(map[string]time.Time),
	}
}

// Run works until the context is done. The first cycle runs immediately.
func (w *SalesSyncWorker) Run(ctx context.Context) {
	ctx = libCommons.ContextWithLogger(ctx, w.logger)

	ticker := time.NewTicker(w.options.Tick)
	defer ticker.Stop()

	for {
		w.RunCycle(ctx)

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// RunCycle syncs every connection that is due and processes the EDI inbox.
func (w *SalesSyncWorker) RunCycle(ctx context.Context) {
	connections, err := w.queries.GetConnectionsToSync(ctx)
	if err != nil {
		w.logger.Errorf("sales sync: failed listing connections: %v", err)

		return
	}

	for i := range connections {
		if ctx.Err() != nil {
			return
		}

		conn := &connections[i]

		if w.isDue(conn) {
			w.sync(ctx, conn)
		}

		if conn.AcquirerType == domain.AcquirerAditum && w.options.InboxDir != "" {
			w.processInbox(ctx, conn)
		}
	}
}

func (w *SalesSyncWorker) isDue(conn *domain.AcquirerConnection) bool {
	interval := time.Duration(conn.SyncIntervalMinutes) * time.Minute
	if interval <= 0 {
		interval = w.options.Interval
	}

	if last, ok := w.lastAttempt[conn.ID]; ok {
		return w.now().Sub(last) >= interval
	}

	// First time this process sees the connection: due if never synced, if the last
	// sync failed, or if the watermark is older than the interval.
	if conn.LastSyncAt == nil || conn.LastSyncStatus != command.SyncStatusSuccess {
		return true
	}

	return w.now().Sub(*conn.LastSyncAt) >= interval
}

func (w *SalesSyncWorker) sync(ctx context.Context, conn *domain.AcquirerConnection) {
	w.lastAttempt[conn.ID] = w.now()

	ctx, cancel := context.WithTimeout(ctx, w.options.Timeout)
	defer cancel()

	result, err := w.commands.SyncSales(ctx, conn.ID)

	switch {
	case errors.Is(err, command.ErrSyncAlreadyRunning):
		w.logger.Infof("sales sync: connection %s (%s): skipped, a manual sync is running", conn.ID, conn.AcquirerType)
	case err != nil:
		w.logger.Errorf("sales sync: connection %s (%s): failed: %v", conn.ID, conn.AcquirerType, err)
	case result.Fetched > 0:
		w.logger.Infof("sales sync: connection %s (%s): fetched %d, ingested %d, already booked %d (window %s)",
			conn.ID, conn.AcquirerType, result.Fetched, result.Ingested, result.Skipped, result.Window)
	}
}

// processInbox imports <inbox>/<connection_id>/*.txt|*.edi|*.ret files, oldest name
// first, then moves each one to processed/ or failed/ with a .result.json beside it.
func (w *SalesSyncWorker) processInbox(ctx context.Context, conn *domain.AcquirerConnection) {
	dir := filepath.Join(w.options.InboxDir, conn.ID)

	entries, err := os.ReadDir(dir) // sorted by name
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			w.logger.Errorf("EDI inbox: connection %s: failed reading %s: %v", conn.ID, dir, err)
		}

		return
	}

	for _, entry := range entries {
		if entry.IsDir() || !slices.Contains([]string{".txt", ".edi", ".ret"}, strings.ToLower(filepath.Ext(entry.Name()))) {
			continue
		}

		if ctx.Err() != nil {
			return
		}

		w.importFile(ctx, conn, dir, entry.Name())
	}
}

func (w *SalesSyncWorker) importFile(ctx context.Context, conn *domain.AcquirerConnection, dir, name string) {
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		w.logger.Errorf("EDI inbox: connection %s: failed reading %s: %v", conn.ID, name, err)

		return
	}

	result, importErr := w.commands.ImportEdi(ctx, conn.ID, name, bytes.NewReader(data))
	if importErr != nil && ctx.Err() != nil {
		// Interrupted by the shutdown: leave the file in the inbox to retry.
		w.logger.Warnf("EDI inbox: connection %s: import of %s interrupted: %v", conn.ID, name, importErr)

		return
	}

	target := inboxProcessed

	if importErr != nil {
		target = inboxFailed
		w.logger.Errorf("EDI inbox: connection %s: %s failed: %v", conn.ID, name, importErr)
	} else {
		w.logger.Infof("EDI inbox: connection %s: %s imported: %d records, %d booked, %d rescheduled, %d divergences",
			conn.ID, name, result.Records, result.Ingested, result.Rescheduled, len(result.Divergences))
	}

	if err := moveWithReport(dir, target, name, result, importErr); err != nil {
		w.logger.Errorf("EDI inbox: connection %s: failed moving %s to %s/: %v", conn.ID, name, target, err)
	}
}

func moveWithReport(dir, target, name string, result *command.EdiImportResult, importErr error) error {
	targetDir := filepath.Join(dir, target)
	if err := os.MkdirAll(targetDir, 0o750); err != nil {
		return err
	}

	report := struct {
		ImportedAt time.Time                `json:"importedAt"`
		Error      string                   `json:"error,omitempty"`
		Result     *command.EdiImportResult `json:"result,omitempty"`
	}{ImportedAt: time.Now().UTC(), Result: result}

	if importErr != nil {
		report.Error = importErr.Error()
	}

	body, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal report: %w", err)
	}

	dest := filepath.Join(targetDir, name)
	if _, err := os.Stat(dest); err == nil { // never over a file of the same name
		dest = filepath.Join(targetDir, fmt.Sprintf("%s.%d", name, time.Now().UnixNano()))
	}

	if err := os.WriteFile(dest+".result.json", body, 0o640); err != nil {
		return fmt.Errorf("write report: %w", err)
	}

	return os.Rename(filepath.Join(dir, name), dest)
}
