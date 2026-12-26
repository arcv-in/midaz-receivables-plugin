package providers

import (
	"context"

	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
)

// AcquirerProvider defines the contract required for any payment acquirer adapter.
//
//go:generate go run go.uber.org/mock/mockgen@v0.6.0 -source=provider.go -destination=provider_mock.go -package=providers
type AcquirerProvider interface {
	Type() domain.AcquirerType
	ValidateCredentials(ctx context.Context, creds *domain.ConnectionCredentials) error
	FetchSales(ctx context.Context, creds *domain.ConnectionCredentials, filter domain.SalesFilter) ([]domain.Sale, error)
	FetchPayoutSchedule(ctx context.Context, creds *domain.ConnectionCredentials, filter domain.PayoutFilter) ([]domain.PayoutSchedule, error)
	ParseWebhook(ctx context.Context, creds *domain.ConnectionCredentials, headers map[string]string, body []byte) (*domain.WebhookEvent, error)
}

// SaleCompleter is implemented by the adapters whose listing of sales leaves out the fee, the card or the customer. It is
// called once for each new sale, because it costs one request to the acquirer.
type SaleCompleter interface {
	CompleteSale(ctx context.Context, creds *domain.ConnectionCredentials, sale *domain.Sale) error
}
