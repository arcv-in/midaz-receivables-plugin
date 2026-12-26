package bootstrap

import (
	"testing"
	"time"

	"github.com/LerianStudio/midaz-plugin-receivables/internal/services/command"
	"github.com/stretchr/testify/assert"
)

func TestConfig_GetDatabaseURI(t *testing.T) {
	t.Run("DatabaseURL takes precedence", func(t *testing.T) {
		cfg := Config{
			DatabaseURL: "postgres://custom_user:custom_pass@db.prod.internal:5432/receivables?sslmode=require",
			DBHost:      "localhost",
		}
		assert.Equal(t, "postgres://custom_user:custom_pass@db.prod.internal:5432/receivables?sslmode=require", cfg.GetDatabaseURI())
	})

	t.Run("DBURI fallback", func(t *testing.T) {
		cfg := Config{
			DBURI:  "postgres://uri_user:uri_pass@db.local:5432/db",
			DBHost: "localhost",
		}
		assert.Equal(t, "postgres://uri_user:uri_pass@db.local:5432/db", cfg.GetDatabaseURI())
	})

	t.Run("Discrete DB parameters assembled properly", func(t *testing.T) {
		cfg := Config{
			DBHost:     "pg-cluster",
			DBPort:     "5433",
			DBUser:     "admin",
			DBPassword: "secretpassword",
			DBName:     "rec_db",
			DBSSLMode:  "disable",
		}
		expected := "postgres://admin:secretpassword@pg-cluster:5433/rec_db?sslmode=disable"
		assert.Equal(t, expected, cfg.GetDatabaseURI())
	})
}

func TestConfig_Validate(t *testing.T) {
	t.Run("Valid configuration with 32-byte key", func(t *testing.T) {
		cfg := Config{
			CredentialsEncryptionKey: "12345678901234567890123456789012",
			MidazOrganizationID:      "01948df2-0000-7000-8000-000000000001",
			MidazLedgerID:            "01948df2-0000-7000-8000-000000000002",
			DBPassword:               "db-pass",
			OpenFinancePluginURL:     "http://localhost:8085",
			InternalAPIToken:         "0123456789abcdef0123456789abcdef",
		}
		assert.NoError(t, cfg.Validate())
	})

	t.Run("Valid configuration with 64-char hex key", func(t *testing.T) {
		cfg := Config{
			CredentialsEncryptionKey: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			MidazOrganizationID:      "01948df2-0000-7000-8000-000000000001",
			MidazLedgerID:            "01948df2-0000-7000-8000-000000000002",
			DBPassword:               "db-pass",
			OpenFinancePluginURL:     "http://localhost:8085",
			InternalAPIToken:         "0123456789abcdef0123456789abcdef",
		}
		assert.NoError(t, cfg.Validate())
	})

	t.Run("Missing encryption key fails", func(t *testing.T) {
		cfg := Config{
			CredentialsEncryptionKey: "",
			MidazOrganizationID:      "01948df2-0000-7000-8000-000000000001",
			MidazLedgerID:            "01948df2-0000-7000-8000-000000000002",
		}
		assert.Error(t, cfg.Validate())
	})

	t.Run("Missing MidazOrganizationID fails", func(t *testing.T) {
		cfg := Config{
			CredentialsEncryptionKey: "12345678901234567890123456789012",
			MidazOrganizationID:      "",
			MidazLedgerID:            "01948df2-0000-7000-8000-000000000002",
		}
		assert.Error(t, cfg.Validate())
	})

	t.Run("Missing MidazLedgerID fails", func(t *testing.T) {
		cfg := Config{
			CredentialsEncryptionKey: "12345678901234567890123456789012",
			MidazOrganizationID:      "01948df2-0000-7000-8000-000000000001",
			MidazLedgerID:            "",
		}
		assert.Error(t, cfg.Validate())
	})

	base := func() Config {
		return Config{
			CredentialsEncryptionKey: "12345678901234567890123456789012",
			MidazOrganizationID:      "01948df2-0000-7000-8000-000000000001",
			MidazLedgerID:            "01948df2-0000-7000-8000-000000000002",
			DBPassword:               "db-pass",
			OpenFinancePluginURL:     "http://localhost:8085",
			InternalAPIToken:         "0123456789abcdef0123456789abcdef",
		}
	}

	t.Run("Missing DB_PASSWORD fails without DATABASE_URL", func(t *testing.T) {
		cfg := base()
		cfg.DBPassword = ""
		assert.Error(t, cfg.Validate())
		cfg.DatabaseURL = "postgres://u:p@db:5432/x"
		assert.NoError(t, cfg.Validate())
	})

	t.Run("Missing or short INTERNAL_API_TOKEN fails", func(t *testing.T) {
		cfg := base()
		cfg.InternalAPIToken = ""
		assert.Error(t, cfg.Validate())
		cfg.InternalAPIToken = "short"
		assert.Error(t, cfg.Validate())
	})

	t.Run("INTERNAL_API_TOKEN is required even without OPENFINANCE_PLUGIN_URL", func(t *testing.T) {
		cfg := base()
		cfg.OpenFinancePluginURL = ""
		cfg.InternalAPIToken = ""
		assert.Error(t, cfg.Validate())
	})
}

// TestConfig_Telemetry tests that telemetry without a collector is refused, instead of failing in silence.
func TestConfig_Telemetry(t *testing.T) {
	cfg := Config{
		CredentialsEncryptionKey: "12345678901234567890123456789012", MidazOrganizationID: "org", MidazLedgerID: "led", DBPassword: "db-pass",
		InternalAPIToken: "0123456789abcdef0123456789abcdef", EnableTelemetry: true,
	}
	assert.ErrorContains(t, cfg.Validate(), "OTEL_EXPORTER_OTLP_ENDPOINT")

	cfg.OtelColExporterEndpoint = "collector:4317"
	assert.NoError(t, cfg.Validate())

	cfg.GatewayAPIToken = cfg.InternalAPIToken
	assert.ErrorContains(t, cfg.Validate(), "must be different")

	cfg.GatewayAPIToken = "short"
	assert.ErrorContains(t, cfg.Validate(), "GATEWAY_API_TOKEN")
}

// TestConfig_Options tests that what makes no sense gets the default, and that no overlap is a choice.
func TestConfig_Options(t *testing.T) {
	cfg := Config{MidazOrganizationID: "org", MidazLedgerID: "led", SalesSyncOverlapHours: -1}
	assert.Equal(t, command.Options{OrganizationID: "org", LedgerID: "led", SyncBackfill: 30 * 24 * time.Hour, SyncOverlap: 24 * time.Hour,
		SyncWindow: 24 * time.Hour, SyncPageSize: 100}, cfg.commandOptions())

	cfg = Config{SalesSyncInitialBackfillDays: 2, SalesSyncWindowHours: 3, SalesSyncPageSize: 5}
	assert.Equal(t, command.Options{SyncBackfill: 48 * time.Hour, SyncWindow: 3 * time.Hour, SyncPageSize: 5}, cfg.commandOptions())

	cfg = Config{SalesSyncTickSeconds: 1, SyncIntervalMinutes: 2, SalesSyncTimeoutMinutes: 3, AditumEdiInboxDir: " /inbox "}
	assert.Equal(t, WorkerOptions{Tick: time.Second, Interval: 2 * time.Minute, Timeout: 3 * time.Minute, InboxDir: "/inbox"}, cfg.workerOptions())
}
