// Package bootstrap puts the service together.
package bootstrap

import (
	"database/sql"
	"time"

	libLog "github.com/LerianStudio/lib-commons/v2/commons/log"
	libOpentelemetry "github.com/LerianStudio/lib-commons/v2/commons/opentelemetry"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/http/in"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/http/out/midaz"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/http/out/openfinance"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/postgres/account"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/postgres/connection"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/postgres/installment"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/postgres/sale"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/providers"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/crypto"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/services/command"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/services/query"
	"github.com/gofiber/fiber/v2"
)

// UseCases are the operations of the service.
type UseCases struct {
	Command *command.UseCase
	Query   *query.UseCase
}

// Outside is the services the use cases talk to.
type Outside struct {
	Midaz       midaz.Repository
	OpenFinance openfinance.Repository
	Providers   *providers.Factory
}

// NewUseCases connects the use cases to the repositories.
func NewUseCases(db *sql.DB, outside Outside, encryptor crypto.Encryptor, options command.Options) UseCases {
	accounts := account.NewPostgreSQLRepository(db)
	connections := connection.NewPostgreSQLRepository(db)
	sales := sale.NewPostgreSQLRepository(db)
	installments := installment.NewPostgreSQLRepository(db)

	return UseCases{
		Command: &command.UseCase{
			AccountRepo: accounts, ConnectionRepo: connections, SaleRepo: sales, InstallmentRepo: installments,
			MidazRepo: outside.Midaz, OpenFinanceRepo: outside.OpenFinance, Providers: outside.Providers,
			Encryptor: encryptor, Options: options, Now: func() time.Time { return time.Now().UTC() },
		},
		Query: &query.UseCase{AccountRepo: accounts, ConnectionRepo: connections, SaleRepo: sales, InstallmentRepo: installments},
	}
}

// NewApp puts the use cases behind their routes.
func NewApp(useCases UseCases, tokens in.Tokens, pluginHost string, logger libLog.Logger, telemetry *libOpentelemetry.Telemetry) *fiber.App {
	return in.NewRouter(logger, telemetry, tokens, in.Handlers{
		Accounts:    &in.AccountHandler{Command: useCases.Command, Query: useCases.Query},
		Connections: &in.ConnectionHandler{Command: useCases.Command, Query: useCases.Query},
		Sales:       &in.SaleHandler{Command: useCases.Command, Query: useCases.Query},
		Settlements: &in.SettlementHandler{Command: useCases.Command, Query: useCases.Query},
		Webhooks:    &in.WebhookHandler{Command: useCases.Command},
		Manifest:    &in.ManifestHandler{PluginHost: pluginHost},
	})
}
