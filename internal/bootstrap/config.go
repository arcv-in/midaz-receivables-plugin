package bootstrap

import (
	"fmt"
	"strings"
	"time"

	"github.com/LerianStudio/midaz-plugin-receivables/internal/services/command"
)

// ApplicationName is the name of the service in logs and traces.
const ApplicationName = "midaz-plugin-receivables"

// MinSecretLength is the minimum length accepted for shared secrets loaded from env.
const MinSecretLength = 32

// Config encapsulates all environment configurations for the Receivables Plugin.
type Config struct {
	EnvName       string `env:"ENV_NAME" default:"development"`
	LogLevel      string `env:"LOG_LEVEL" default:"info"`
	ServerAddress string `env:"SERVER_ADDRESS" default:"0.0.0.0:8082"`
	PluginHost    string `env:"PLUGIN_HOST" default:"http://localhost:8082"`

	// Cryptographic master key for credentials encryption at rest (32 bytes or 64 hex characters)
	CredentialsEncryptionKey string `env:"CREDENTIALS_ENCRYPTION_KEY"`

	// PostgreSQL Database Settings (DATABASE_URL connection string takes precedence over discrete DB_* parameters)
	DatabaseURL   string `env:"DATABASE_URL" default:""`
	DBURI         string `env:"DB_URI" default:""`
	DBHost        string `env:"DB_HOST" default:"localhost"`
	DBPort        string `env:"DB_PORT" default:"5432"`
	DBUser        string `env:"DB_USER" default:"midaz"`
	DBPassword    string `env:"DB_PASSWORD"` // required unless DATABASE_URL/DB_URI is set; no default
	DBName        string `env:"DB_NAME" default:"plugin_receivables"`
	DBSSLMode     string `env:"DB_SSLMODE" default:"disable"`
	DBAutoMigrate bool   `env:"DB_AUTO_MIGRATE" default:"true"`

	// Midaz Ledger Core Settings
	MidazOnboardingURL  string `env:"MIDAZ_ONBOARDING_URL" default:"http://localhost:3000"`
	MidazTransactionURL string `env:"MIDAZ_TRANSACTION_URL" default:"http://localhost:3001"`
	MidazOrganizationID string `env:"MIDAZ_ORGANIZATION_ID"`
	MidazLedgerID       string `env:"MIDAZ_LEDGER_ID"`
	MidazAuthToken      string `env:"MIDAZ_AUTH_TOKEN" default:""`
	// TTL (seconds) of the X-Idempotency key kept by Midaz in Redis. 0 = 24h.
	MidazIdempotencyTTLSeconds int `env:"MIDAZ_IDEMPOTENCY_TTL_SECONDS" default:"86400"`

	// Shared secret of the Arcv internal API, sent as "Authorization: Bearer <token>".
	// The same value is configured in both plugins and in the Arcv reconciler: it protects
	// this plugin's /v1/internal/* routes and is sent on calls to the Open Finance plugin's
	// /v1/internal/* routes. Required, no default.
	InternalAPIToken string `env:"INTERNAL_API_TOKEN"`

	// Secret of the Arcv gateway, the only public entry point. Requests with it act for the company
	// in X-Arcv-Company-Id. Empty = the user-facing /v1 routes only accept INTERNAL_API_TOKEN.
	GatewayAPIToken string `env:"GATEWAY_API_TOKEN"`

	// Inter-Plugin Integration (Open Finance Plugin :8085)
	OpenFinancePluginURL string `env:"OPENFINANCE_PLUGIN_URL" default:"http://localhost:8085"`

	// Worker Schedule Settings
	SyncIntervalMinutes int `env:"SYNC_INTERVAL_MINUTES" default:"60"`
	// Acquirer Sales Sync Worker (pulls sales from SumUp, PagBank and Aditum per connection).
	// Each connection is synced every acquirer_connections.sync_interval_minutes; the worker
	// wakes every SALES_SYNC_TICK_SECONDS to find connections that are due.
	SalesSyncEnabled             bool `env:"SALES_SYNC_ENABLED" default:"true"`
	SalesSyncTickSeconds         int  `env:"SALES_SYNC_TICK_SECONDS" default:"60"`
	SalesSyncInitialBackfillDays int  `env:"SALES_SYNC_INITIAL_BACKFILL_DAYS" default:"30"`
	SalesSyncOverlapHours        int  `env:"SALES_SYNC_OVERLAP_HOURS" default:"24"`
	SalesSyncWindowHours         int  `env:"SALES_SYNC_WINDOW_HOURS" default:"24"`
	SalesSyncPageSize            int  `env:"SALES_SYNC_PAGE_SIZE" default:"100"`
	SalesSyncTimeoutMinutes      int  `env:"SALES_SYNC_TIMEOUT_MINUTES" default:"15"`

	// Aditum EDI 3.2 inbox: files dropped in <dir>/<connection_id>/ are imported by the sync
	// worker and moved to processed/ or failed/. Empty disables the inbox (upload endpoint still works).
	AditumEdiInboxDir string `env:"ADITUM_EDI_INBOX_DIR" default:""`

	// Traces and metrics, sent to an OpenTelemetry collector.
	EnableTelemetry         bool   `env:"ENABLE_TELEMETRY" default:"false"`
	OtelServiceVersion      string `env:"OTEL_RESOURCE_SERVICE_VERSION"`
	OtelDeploymentEnv       string `env:"OTEL_RESOURCE_DEPLOYMENT_ENVIRONMENT"`
	OtelColExporterEndpoint string `env:"OTEL_EXPORTER_OTLP_ENDPOINT"`
}

// GetDatabaseURI resolves the active PostgreSQL connection string.
func (c *Config) GetDatabaseURI() string {
	if strings.TrimSpace(c.DatabaseURL) != "" {
		return c.DatabaseURL
	}
	if strings.TrimSpace(c.DBURI) != "" {
		return c.DBURI
	}
	return fmt.Sprintf("postgres://%s:%s@%s:%s/%s?sslmode=%s",
		c.DBUser, c.DBPassword, c.DBHost, c.DBPort, c.DBName, c.DBSSLMode,
	)
}

// Validate ensures all mandatory configurations are present and valid.
func (c *Config) Validate() error {
	if len(c.CredentialsEncryptionKey) != 32 && len(c.CredentialsEncryptionKey) != 64 {
		return fmt.Errorf("config: CREDENTIALS_ENCRYPTION_KEY must be 32 raw bytes or 64 hex characters (received %d bytes)", len(c.CredentialsEncryptionKey))
	}
	if strings.TrimSpace(c.MidazOrganizationID) == "" {
		return fmt.Errorf("config: MIDAZ_ORGANIZATION_ID is required")
	}
	if strings.TrimSpace(c.MidazLedgerID) == "" {
		return fmt.Errorf("config: MIDAZ_LEDGER_ID is required")
	}
	if strings.TrimSpace(c.DatabaseURL) == "" && strings.TrimSpace(c.DBURI) == "" && c.DBPassword == "" {
		return fmt.Errorf("config: DB_PASSWORD is required when DATABASE_URL/DB_URI is not set")
	}
	if len(c.InternalAPIToken) < MinSecretLength {
		return fmt.Errorf("config: INTERNAL_API_TOKEN must be set (at least %d characters)", MinSecretLength)
	}
	if c.GatewayAPIToken != "" && len(c.GatewayAPIToken) < MinSecretLength {
		return fmt.Errorf("config: GATEWAY_API_TOKEN must have at least %d characters", MinSecretLength)
	}
	if c.GatewayAPIToken == c.InternalAPIToken {
		return fmt.Errorf("config: GATEWAY_API_TOKEN and INTERNAL_API_TOKEN must be different")
	}
	if c.EnableTelemetry && c.OtelColExporterEndpoint == "" {
		return fmt.Errorf("config: OTEL_EXPORTER_OTLP_ENDPOINT is required when ENABLE_TELEMETRY is true")
	}
	return nil
}

func (c *Config) commandOptions() command.Options {
	overlap := c.SalesSyncOverlapHours
	if overlap < 0 { // zero is a choice: ask for nothing again
		overlap = 24
	}

	return command.Options{
		OrganizationID: c.MidazOrganizationID,
		LedgerID:       c.MidazLedgerID,
		SyncBackfill:   time.Duration(positiveOr(c.SalesSyncInitialBackfillDays, 30)) * 24 * time.Hour,
		SyncOverlap:    time.Duration(overlap) * time.Hour,
		SyncWindow:     time.Duration(positiveOr(c.SalesSyncWindowHours, 24)) * time.Hour,
		SyncPageSize:   positiveOr(c.SalesSyncPageSize, 100),
	}
}

func (c *Config) workerOptions() WorkerOptions {
	return WorkerOptions{
		Tick:     time.Duration(c.SalesSyncTickSeconds) * time.Second,
		Interval: time.Duration(c.SyncIntervalMinutes) * time.Minute,
		Timeout:  time.Duration(c.SalesSyncTimeoutMinutes) * time.Minute,
		InboxDir: strings.TrimSpace(c.AditumEdiInboxDir),
	}
}

func positiveOr(value, fallback int) int {
	if value > 0 {
		return value
	}

	return fallback
}
