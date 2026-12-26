package bootstrap

import (
	"context"
	"os"
	"os/signal"
	"syscall"
	"time"

	libCommons "github.com/LerianStudio/lib-commons/v2/commons"
	libLog "github.com/LerianStudio/lib-commons/v2/commons/log"
	libOpentelemetry "github.com/LerianStudio/lib-commons/v2/commons/opentelemetry"
	libZap "github.com/LerianStudio/lib-commons/v2/commons/zap"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/http/in"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/http/out/midaz"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/http/out/openfinance"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/postgres"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/providers"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/providers/aditum"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/providers/pagbank"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/providers/sumup"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/crypto"
	"github.com/gofiber/fiber/v2"
)

const shutdownTimeout = 10 * time.Second

// Service is the application glue where we put all top level components to be used.
type Service struct {
	App     *fiber.App
	Address string
	// Worker runs until its context is done. It is nil when the automatic sync is off.
	Worker    func(context.Context)
	Logger    libLog.Logger
	Telemetry *libOpentelemetry.Telemetry
	Close     func() error
}

// InitServers initiates the server and everything it needs.
func InitServers() *Service {
	logger := libZap.InitializeLogger()

	cfg := &Config{}
	if err := libCommons.SetConfigFromEnvVars(cfg); err != nil {
		logger.Fatalf("Invalid configuration: %v", err)
	}

	if err := cfg.Validate(); err != nil {
		logger.Fatalf("Invalid configuration: %v", err)
	}

	telemetry := libOpentelemetry.InitializeTelemetry(&libOpentelemetry.TelemetryConfig{
		LibraryName:               ApplicationName,
		ServiceName:               ApplicationName,
		ServiceVersion:            cfg.OtelServiceVersion,
		DeploymentEnv:             cfg.OtelDeploymentEnv,
		CollectorExporterEndpoint: cfg.OtelColExporterEndpoint,
		EnableTelemetry:           cfg.EnableTelemetry,
		Logger:                    logger,
	})

	encryptor, err := crypto.NewGCMEncryptor(cfg.CredentialsEncryptionKey)
	if err != nil {
		logger.Fatalf("Invalid configuration: %v", err)
	}

	db, err := postgres.ConnectPostgres(cfg.GetDatabaseURI())
	if err != nil {
		logger.Fatalf("Database: %v", err)
	}

	ctx := libCommons.ContextWithLogger(context.Background(), logger)

	if cfg.DBAutoMigrate {
		if err := postgres.NewMigrator(db, logger).MigrateUp(ctx); err != nil {
			logger.Fatalf("Database migration failed: %v", err)
		}
	}

	acquirers := providers.NewFactory()
	acquirers.Register(sumup.NewAdapter("", nil))
	acquirers.Register(pagbank.NewAdapter("", nil))
	acquirers.Register(aditum.NewAdapter("", "", nil))

	useCases := NewUseCases(db, Outside{
		Midaz: midaz.NewClient(midaz.Options{
			OnboardingURL: cfg.MidazOnboardingURL, TransactionURL: cfg.MidazTransactionURL,
			AuthToken: cfg.MidazAuthToken, IdempotencyTTLSeconds: cfg.MidazIdempotencyTTLSeconds,
		}, nil),
		OpenFinance: openfinance.NewClient(cfg.OpenFinancePluginURL, cfg.InternalAPIToken, nil),
		Providers:   acquirers,
	}, encryptor, cfg.commandOptions())

	// Midaz may not be up yet: the sales wait for these accounts, and nothing else does.
	if err := useCases.Command.EnsureAcquirerAccounts(ctx); err != nil {
		logger.Warnf("The accounts of the acquirers were not verified in Midaz: %v", err)
	}

	service := &Service{
		App:     NewApp(useCases, in.Tokens{Internal: cfg.InternalAPIToken, Gateway: cfg.GatewayAPIToken}, cfg.PluginHost, logger, telemetry),
		Address: cfg.ServerAddress, Logger: logger, Telemetry: telemetry, Close: db.Close,
	}

	if cfg.SalesSyncEnabled {
		service.Worker = NewSalesSyncWorker(useCases.Query, useCases.Command, cfg.workerOptions(), logger).Run
	}

	return service
}

// Run serves until the process is asked to stop, and lets what is in progress finish. A server that can not
// listen ends the process, instead of staying up without answering.
func (s *Service) Run() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	failed := make(chan error, 1)

	go func() { failed <- s.App.Listen(s.Address) }()

	worker := make(chan struct{})

	go func() {
		defer close(worker)

		if s.Worker != nil {
			s.Worker(ctx)
		}
	}()

	s.Logger.Infof("%s listening on %s", ApplicationName, s.Address)

	select {
	case err := <-failed:
		s.Logger.Fatalf("Server: %v", err)
	case <-ctx.Done():
	}

	s.Logger.Info("Shutting down")
	<-worker

	if err := s.App.ShutdownWithTimeout(shutdownTimeout); err != nil {
		s.Logger.Errorf("Shutdown: %v", err)
	}

	s.Telemetry.ShutdownTelemetry()

	if err := s.Close(); err != nil {
		s.Logger.Errorf("Close database: %v", err)
	}
}
