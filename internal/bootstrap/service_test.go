package bootstrap

import (
	"context"
	"errors"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	libLog "github.com/LerianStudio/lib-commons/v2/commons/log"
	libOpentelemetry "github.com/LerianStudio/lib-commons/v2/commons/opentelemetry"
	"github.com/gofiber/fiber/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRun tests that the server answers and the worker works until the process is asked to stop, and that the database is closed last.
func TestRun(t *testing.T) {
	logger := &libLog.NoneLogger{}
	listening, working, done := make(chan struct{}), make(chan struct{}), make(chan struct{})

	app := fiber.New(fiber.Config{DisableStartupMessage: true})
	app.Hooks().OnListen(func(fiber.ListenData) error {
		close(listening)
		return nil
	})

	var stopped, closed atomic.Bool

	service := &Service{
		App: app, Address: "127.0.0.1:0", Logger: logger,
		Telemetry: libOpentelemetry.InitializeTelemetry(&libOpentelemetry.TelemetryConfig{LibraryName: ApplicationName, Logger: logger}),
		Worker: func(ctx context.Context) {
			close(working)
			<-ctx.Done()
			stopped.Store(true)
		},
		Close: func() error {
			closed.Store(stopped.Load())
			return errors.New("already closed")
		},
	}

	go func() {
		service.Run()
		close(done)
	}()

	wait := func(what string, c chan struct{}) {
		select {
		case <-c:
		case <-time.After(5 * time.Second):
			t.Fatal("never " + what)
		}
	}

	wait("listened", listening)
	wait("worked", working)
	require.NoError(t, syscall.Kill(syscall.Getpid(), syscall.SIGTERM))
	wait("stopped", done)
	assert.True(t, closed.Load(), "the worker stops before the database is closed")
}
