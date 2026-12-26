package in

import (
	libLog "github.com/LerianStudio/lib-commons/v2/commons/log"
	libHTTP "github.com/LerianStudio/lib-commons/v2/commons/net/http"
	libOpentelemetry "github.com/LerianStudio/lib-commons/v2/commons/opentelemetry"
	"github.com/gofiber/fiber/v2"
	"github.com/gofiber/fiber/v2/middleware/recover"

	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
)

const appName = "midaz-plugin-receivables"

// Handlers answer the routes.
type Handlers struct {
	Accounts    *AccountHandler
	Connections *ConnectionHandler
	Sales       *SaleHandler
	Settlements *SettlementHandler
	Webhooks    *WebhookHandler
	Manifest    *ManifestHandler
}

// Tokens say who is calling: the gateway, for a person, or another service. Without the one of the gateway, only the services can call.
type Tokens struct{ Internal, Gateway string }

// NewRouter registers the routes to the Server.
func NewRouter(logger libLog.Logger, telemetry *libOpentelemetry.Telemetry, tokens Tokens, h Handlers) *fiber.App {
	f := fiber.New(fiber.Config{
		DisableStartupMessage: true,
		AppName:               appName,
		Immutable:             true,
		ErrorHandler:          WithError,
	})

	f.Use(withLogging(logger))
	f.Use(recover.New())

	if telemetry != nil && telemetry.EnableTelemetry {
		f.Use(libHTTP.NewTelemetryMiddleware(telemetry).WithTelemetry(telemetry, "/health", "/ready"))
	}

	// Probes and the manifest of the Midaz Console.
	f.Get("/health", func(c *fiber.Ctx) error { return c.JSON(fiber.Map{"status": "healthy", "app": appName}) })
	f.Get("/ready", func(c *fiber.Ctx) error { return c.JSON(fiber.Map{"status": "ready"}) })
	f.Get("/api/manifest", h.Manifest.GetManifest)

	v1 := f.Group("/v1", refuseNUL)

	// Other services.
	internal := v1.Group("/internal", withInternalToken(tokens))
	internal.Post("/settlements", h.Settlements.SettleDeposit)
	internal.Get("/sales/changes", h.Sales.GetChanges)

	// Acquirers, which sign what they send.
	v1.Post("/webhooks/sumup/:connection_id", h.Webhooks.Receive(domain.AcquirerSumUp))
	v1.Post("/webhooks/pagbank/:connection_id", h.Webhooks.Receive(domain.AcquirerPagBank))
	v1.Post("/webhooks/aditum/:connection_id", h.Webhooks.Receive(domain.AcquirerAditum))

	// Everything from here on needs a caller, and before the routes, so that who has no token does not learn which ones exist.
	v1.Use(withCaller(tokens))

	// Receivables accounts.
	accounts := v1.Group("/accounts/receivables")
	accounts.Post("/", h.Accounts.CreateAccount)
	accounts.Get("/", h.Accounts.GetAccounts)
	accounts.Use("/:id", withOwnAccount(h.Accounts.Query))
	accounts.Get("/:id", h.Accounts.GetAccount)
	accounts.Get("/:id/calendar", h.Accounts.GetCalendar)
	accounts.Post("/:id/connections", h.Connections.CreateConnection)
	accounts.Get("/:id/connections", h.Connections.GetConnections)

	// Connections to the acquirers.
	connections := v1.Group("/connections")
	connections.Get("/", h.Connections.GetOverviews)
	connections.Use("/:id", withOwnConnection(h.Connections.Query))
	connections.Put("/:id/secret", h.Connections.ReplaceSecret)
	connections.Put("/:id/rates", h.Connections.ReplaceAgreedRates)
	connections.Put("/:id/reversal-rule", h.Connections.ReplaceReversalRule)
	connections.Post("/:id/sync", h.Connections.SyncSales)
	connections.Post("/:id/edi", h.Connections.ImportEdi)
	connections.Delete("/:id", h.Connections.Disconnect)
	connections.Post("/:id/sales/:nsu/cancel", h.Sales.ReverseSale(domain.ReversalKindCancellation))
	connections.Post("/:id/sales/:nsu/chargeback", h.Sales.ReverseSale(domain.ReversalKindChargeback))
	connections.Put("/:id/sales/:nsu/fee-returned", h.Sales.SetFeeReturned)

	// What is to be paid, and the sales behind it.
	v1.Get("/installments", h.Settlements.GetInstallments)
	v1.Get("/agenda", h.Sales.GetAgenda)
	v1.Get("/sales", h.Sales.GetSales)
	v1.Get("/sales/:id", h.Sales.GetSale)
	v1.Get("/reports/sales", h.Sales.GetSalesReport)
	v1.Get("/reports/losses", h.Sales.GetLossesReport)

	return f
}
