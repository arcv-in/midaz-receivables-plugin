package bootstrap

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	libLog "github.com/LerianStudio/lib-commons/v2/commons/log"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/services/command"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var noon = time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)

// fakeSales plays the use cases: it has these connections, and records what the worker asks for.
type fakeSales struct {
	connections []domain.AcquirerConnection
	err         error
	synced      []string
	syncErr     error
	imported    []string
	importing   func(name, data string) error
}

func (f *fakeSales) GetConnectionsToSync(context.Context) ([]domain.AcquirerConnection, error) {
	return f.connections, f.err
}

func (f *fakeSales) SyncSales(_ context.Context, id string) (*command.SyncSalesResult, error) {
	f.synced = append(f.synced, id)
	return &command.SyncSalesResult{ConnectionID: id, Fetched: 1}, f.syncErr
}

func (f *fakeSales) ImportEdi(_ context.Context, id, name string, file io.Reader) (*command.EdiImportResult, error) {
	f.imported = append(f.imported, name)

	data, err := io.ReadAll(file)
	if err != nil {
		return nil, err
	}

	return &command.EdiImportResult{ConnectionID: id, Records: 1}, f.importing(name, string(data))
}

func newWorker(sales *fakeSales, options WorkerOptions) *SalesSyncWorker {
	w := NewSalesSyncWorker(sales, sales, options, &libLog.NoneLogger{})
	w.now = func() time.Time { return noon }

	return w
}

// inbox is a worker with one Aditum connection that is not due, and the directory where its files are left.
func inbox(t *testing.T, sales *fakeSales, files map[string]string) (*SalesSyncWorker, string) {
	t.Helper()

	dir := t.TempDir()
	sales.connections = []domain.AcquirerConnection{{ID: "conn", AcquirerType: domain.AcquirerAditum, LastSyncAt: &noon, LastSyncStatus: command.SyncStatusSuccess}}
	connDir := filepath.Join(dir, "conn")
	require.NoError(t, os.MkdirAll(connDir, 0o750))

	for name, content := range files {
		require.NoError(t, os.WriteFile(filepath.Join(connDir, name), []byte(content), 0o600))
	}

	return newWorker(sales, WorkerOptions{InboxDir: dir}), connDir
}

// TestRunCycle_Intervals tests that each connection is synced on its own interval, and at once when it never was or when it failed.
func TestRunCycle_Intervals(t *testing.T) {
	recent, old := noon.Add(-10*time.Minute), noon.Add(-2*time.Hour)
	sales := &fakeSales{connections: []domain.AcquirerConnection{
		{ID: "never", SyncIntervalMinutes: 60},
		{ID: "recent", SyncIntervalMinutes: 60, LastSyncAt: &recent, LastSyncStatus: "SUCCESS"},
		{ID: "old", LastSyncAt: &old, LastSyncStatus: "SUCCESS"}, // without its own interval, it gets the one of the service
		{ID: "failed", SyncIntervalMinutes: 60, LastSyncAt: &recent, LastSyncStatus: "ERROR"},
	}}
	w := newWorker(sales, WorkerOptions{})

	w.RunCycle(context.Background())
	assert.Equal(t, []string{"never", "old", "failed"}, sales.synced)

	// A minute later nothing is due, until each interval passes again.
	w.now = func() time.Time { return noon.Add(time.Minute) }
	w.RunCycle(context.Background())
	assert.Len(t, sales.synced, 3)

	w.now = func() time.Time { return noon.Add(61 * time.Minute) }
	w.RunCycle(context.Background())
	assert.Len(t, sales.synced, 7, "recent is due too: 71 minutes since its last sync")
}

// TestRunCycle_Failures tests that one connection failing does not stop the others, and that nothing starts after the worker is stopped.
func TestRunCycle_Failures(t *testing.T) {
	for _, err := range []error{errors.New("acquirer down"), command.ErrSyncAlreadyRunning} {
		sales := &fakeSales{connections: []domain.AcquirerConnection{{ID: "a"}, {ID: "b"}}, syncErr: err}
		newWorker(sales, WorkerOptions{}).RunCycle(context.Background())
		assert.Equal(t, []string{"a", "b"}, sales.synced)
	}

	stopped, stop := context.WithCancel(context.Background())
	stop()

	sales := &fakeSales{connections: []domain.AcquirerConnection{{ID: "a"}}}
	newWorker(sales, WorkerOptions{}).RunCycle(stopped)
	assert.Empty(t, sales.synced)

	sales.err = errors.New("database down")
	newWorker(sales, WorkerOptions{}).RunCycle(context.Background())
	assert.Empty(t, sales.synced)
}

// TestInbox tests that each file is imported once, and leaves the inbox with a report beside it.
func TestInbox(t *testing.T) {
	sales := &fakeSales{importing: func(_, data string) error {
		if data == "bad" {
			return errors.New("broken file")
		}

		return nil
	}}
	w, dir := inbox(t, sales, map[string]string{"a.txt": "ok", "b.TXT": "bad", "notes.md": "ignored"})

	w.RunCycle(context.Background())
	assert.Equal(t, []string{"a.txt", "b.TXT"}, sales.imported)
	assert.Empty(t, sales.synced)

	for _, name := range []string{"processed/a.txt", "processed/a.txt.result.json", "failed/b.TXT", "notes.md"} {
		assert.FileExists(t, filepath.Join(dir, name))
	}

	assert.NoFileExists(t, filepath.Join(dir, "a.txt"))

	report, err := os.ReadFile(filepath.Join(dir, "failed", "b.TXT.result.json"))
	require.NoError(t, err)
	assert.Contains(t, string(report), "broken file")

	// Another file with the same name does not go over the first.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("ok, again"), 0o600))
	w.RunCycle(context.Background())

	kept, err := os.ReadFile(filepath.Join(dir, "processed", "a.txt"))
	require.NoError(t, err)
	assert.Equal(t, "ok", string(kept))

	second, err := filepath.Glob(filepath.Join(dir, "processed", "a.txt.*[0-9]"))
	require.NoError(t, err)
	assert.Len(t, second, 1)
}

// TestInbox_Stopped tests that a file interrupted by the shutdown stays in the inbox, to be tried again.
func TestInbox_Stopped(t *testing.T) {
	ctx, stop := context.WithCancel(context.Background())
	sales := &fakeSales{importing: func(string, string) error {
		stop()
		return ctx.Err()
	}}
	w, dir := inbox(t, sales, map[string]string{"a.txt": "", "b.txt": ""})

	w.RunCycle(ctx)
	assert.Equal(t, []string{"a.txt"}, sales.imported)
	assert.FileExists(t, filepath.Join(dir, "a.txt"))
}

// TestInbox_DiskFailures tests an inbox that nobody created, one that is not a directory, and files that can not be read or moved.
func TestInbox_DiskFailures(t *testing.T) {
	sales := &fakeSales{importing: func(string, string) error { return nil }}
	w, dir := inbox(t, sales, map[string]string{"a.txt": "ok", "processed": "a file where the directory should be"})
	require.NoError(t, os.Symlink("/nowhere", filepath.Join(dir, "gone.txt")))

	w.RunCycle(context.Background())
	assert.Equal(t, []string{"a.txt"}, sales.imported)
	assert.FileExists(t, filepath.Join(dir, "a.txt"))

	w.options.InboxDir = filepath.Join(dir, "missing")
	w.RunCycle(context.Background())

	require.NoError(t, os.WriteFile(filepath.Join(dir, "conn"), nil, 0o600))

	w.options.InboxDir = dir
	w.RunCycle(context.Background())
	assert.Len(t, sales.imported, 1)
}

// TestWorkerRun tests that the first cycle is immediate, that it repeats, and that it ends with its context.
func TestWorkerRun(t *testing.T) {
	ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()

	sales := &fakeSales{connections: []domain.AcquirerConnection{{ID: "a"}}}
	w := newWorker(sales, WorkerOptions{Tick: time.Millisecond, Interval: time.Hour, Timeout: time.Minute})

	hours := 0
	w.now = func() time.Time {
		if hours++; len(sales.synced) == 2 {
			stop()
		}

		return noon.Add(time.Duration(hours) * time.Hour)
	}

	w.Run(ctx)
	require.ErrorIs(t, ctx.Err(), context.Canceled)
	assert.GreaterOrEqual(t, len(sales.synced), 2)
}
