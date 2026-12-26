package command

import (
	"context"
	"errors"
	"fmt"

	libCommons "github.com/LerianStudio/lib-commons/v2/commons"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
)

// ErrWebhookConnectionNotFound is returned when nothing connected is waiting for the webhook.
var ErrWebhookConnectionNotFound = &domain.Error{Kind: domain.KindNotFound, Message: "connection not found"}

// ReceiveWebhookInput is what an acquirer sent.
type ReceiveWebhookInput struct {
	Acquirer     domain.AcquirerType // of the route
	ConnectionID string
	Headers      map[string]string
	Body         []byte
}

// WebhookResult says what became of a webhook. The names are the ones of the answer.
type WebhookResult struct {
	Status string `json:"status"`
	Event  string `json:"event"`
	Reason string `json:"reason,omitempty"`
	// Installments is only there when a sale was undone.
	Installments *[]InstallmentReversalResult `json:"installments,omitempty"`
}

// ReceiveWebhook books the sale of an event of an acquirer, or undoes it.
func (uc *UseCase) ReceiveWebhook(ctx context.Context, input ReceiveWebhookInput) (*WebhookResult, error) {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "command.receive_webhook")
	defer span.End()

	conn, err := uc.ConnectionRepo.Find(ctx, input.ConnectionID)
	if errors.Is(err, domain.ErrConnectionNotFound) {
		return nil, ErrWebhookConnectionNotFound
	}

	if err != nil {
		return nil, err
	}

	// A connection only accepts webhooks on its own acquirer route, so that one
	// acquirer's (weaker) auth scheme can never be used to post another's events.
	if conn.AcquirerType != input.Acquirer || conn.Status == domain.ConnectionStatusInactive {
		return nil, ErrWebhookConnectionNotFound
	}

	creds, err := uc.openCredentials(conn)
	if err != nil {
		return nil, err
	}

	provider, err := uc.Providers.Get(input.Acquirer)
	if err != nil {
		return nil, err
	}

	event, err := provider.ParseWebhook(ctx, creds, input.Headers, input.Body)
	if errors.Is(err, domain.ErrWebhookUnauthorized) {
		return nil, domain.ErrWebhookUnauthorized
	}

	if err != nil {
		return nil, domain.Invalid("failed parsing webhook: " + err.Error())
	}

	result := &WebhookResult{Status: "processed", Event: event.Type}

	if event.Sale == nil {
		return result, nil
	}

	if event.Type == domain.WebhookEventSaleCancelled || event.Type == domain.WebhookEventChargeback {
		return uc.reverseFromWebhook(ctx, conn, event, result)
	}

	event.Sale.ConnectionID = conn.ID
	event.Sale.ReceivablesAccountID = conn.ReceivablesAccountID

	if err := completeSale(ctx, provider, creds, event.Sale); err != nil {
		return nil, fmt.Errorf("failed completing sale: %w", err)
	}

	if err := uc.IngestSale(ctx, event.Sale); err != nil {
		return nil, fmt.Errorf("failed ingesting sale: %w", err)
	}

	return result, nil
}

func (uc *UseCase) reverseFromWebhook(ctx context.Context, conn *domain.AcquirerConnection, event *domain.WebhookEvent, result *WebhookResult) (*WebhookResult, error) {
	kind := domain.ReversalKindCancellation
	if event.Type == domain.WebhookEventChargeback {
		kind = domain.ReversalKindChargeback
	}

	installments, err := uc.ReverseSale(ctx, ReverseSaleInput{
		ConnectionID: conn.ID,
		NSU:          event.Sale.NSU,
		Kind:         kind,
		Reason:       fmt.Sprintf("%s webhook (%s)", conn.AcquirerType, event.Type),
	})
	if errors.Is(err, ErrReverseSaleNotFound) {
		// Cancelled before it was ever booked: nothing to undo, and it must not be ingested as a sale.
		result.Status, result.Reason = "ignored", "sale not booked"

		return result, nil
	}

	if err != nil {
		return nil, fmt.Errorf("failed reversing sale: %w", err)
	}

	result.Installments = &installments

	return result, nil
}
