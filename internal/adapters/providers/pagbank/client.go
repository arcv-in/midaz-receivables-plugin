package pagbank

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	libCommons "github.com/LerianStudio/lib-commons/v2/commons"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/providers/webhookauth"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
	"github.com/shopspring/decimal"
)

var (
	ErrMissingToken = errors.New("pagbank: token or api_key is required in credentials")
	// ErrSalesPageTruncated means the charges listing returned a full page and sales may be missing.
	ErrSalesPageTruncated = errors.New("pagbank: charges page is full, results may be truncated")
)

type Adapter struct {
	baseURL    string
	ediURL     string
	httpClient *http.Client
}

func NewAdapter(baseURL string, httpClient *http.Client) *Adapter {
	if baseURL == "" {
		baseURL = "https://api.pagseguro.com"
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 30 * time.Second}
	}
	return &Adapter{
		baseURL:    baseURL,
		ediURL:     defaultEDIURL,
		httpClient: httpClient,
	}
}

// WithEDIURL changes where the EDI statement is read from (tests).
func (a *Adapter) WithEDIURL(url string) *Adapter {
	a.ediURL = url
	return a
}

func (a *Adapter) Type() domain.AcquirerType {
	return domain.AcquirerPagBank
}

func (a *Adapter) getToken(creds *domain.ConnectionCredentials) string {
	if creds.Token != "" {
		return creds.Token
	}
	return creds.APIKey
}

// ValidateCredentials verifies API token against the PagBank charges API.
func (a *Adapter) ValidateCredentials(ctx context.Context, creds *domain.ConnectionCredentials) error {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "pagbank.validate_credentials")
	defer span.End()

	token := a.getToken(creds)
	if token == "" {
		return ErrMissingToken
	}
	if usesEDI(creds) {
		yesterday := time.Now().In(brazil).AddDate(0, 0, -1).Format(time.DateOnly)
		_, _, err := a.fetchEDIPage(ctx, creds, yesterday, 1, 1)
		return err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.baseURL+"/charges?limit=1", nil)
	if err != nil {
		return fmt.Errorf("pagbank: failed to create validation request: %w", err)
	}

	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")

	resp, err := a.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("pagbank: validation request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return fmt.Errorf("pagbank: invalid credentials (HTTP %d)", resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("pagbank: unexpected validation status code: %d", resp.StatusCode)
	}

	return nil
}

// FetchSales retrieves the sales of the EDI statement or, for an account token, the settled and authorized
// charges, which have no fee.
func (a *Adapter) FetchSales(ctx context.Context, creds *domain.ConnectionCredentials, filter domain.SalesFilter) ([]domain.Sale, error) {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "pagbank.fetch_sales")
	defer span.End()

	token := a.getToken(creds)
	if token == "" {
		return nil, ErrMissingToken
	}
	if usesEDI(creds) {
		return a.fetchEDISales(ctx, creds, filter)
	}

	limit := filter.Limit
	if limit <= 0 || limit > 100 {
		limit = 100
	}

	endpoint := fmt.Sprintf("%s/charges?limit=%d", a.baseURL, limit)
	if !filter.StartDate.IsZero() {
		endpoint += "&begin_date=" + filter.StartDate.Format("2006-01-02")
	}
	if !filter.EndDate.IsZero() {
		endpoint += "&end_date=" + filter.EndDate.Format("2006-01-02")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("pagbank: failed to create fetch sales request: %w", err)
	}

	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")

	resp, err := a.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("pagbank: fetch sales request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("pagbank: fetch sales returned HTTP %d: %s", resp.StatusCode, string(body))
	}

	var chargesResp PagBankChargesResponse
	if err := json.NewDecoder(resp.Body).Decode(&chargesResp); err != nil {
		return nil, fmt.Errorf("pagbank: failed to decode charges response: %w", err)
	}

	// The charges listing has no pagination cursor. A full page means sales may have been
	// cut off, so fail loudly instead of silently dropping them; the sync worker queries
	// one-day windows, so this only trips on days with more sales than one page holds.
	if len(chargesResp.Charges) >= limit {
		return nil, fmt.Errorf("%w: %d charges returned for %s..%s with page size %d",
			ErrSalesPageTruncated, len(chargesResp.Charges),
			filter.StartDate.Format("2006-01-02"), filter.EndDate.Format("2006-01-02"), limit)
	}

	sales := make([]domain.Sale, 0, len(chargesResp.Charges))
	for _, charge := range chargesResp.Charges {
		if charge.Status != "PAID" && charge.Status != "AUTHORIZED" {
			continue
		}
		sale, err := NormalizeSale(&charge, "", "")
		if err != nil {
			return nil, fmt.Errorf("pagbank: failed to normalize charge %s: %w", charge.ID, err)
		}
		sales = append(sales, *sale)
	}

	return sales, nil
}

// FetchPayoutSchedule retrieves scheduled transfers and settlements.
func (a *Adapter) FetchPayoutSchedule(ctx context.Context, creds *domain.ConnectionCredentials, filter domain.PayoutFilter) ([]domain.PayoutSchedule, error) {
	token := a.getToken(creds)
	if token == "" {
		return nil, ErrMissingToken
	}

	endpoint := fmt.Sprintf("%s/transfers?limit=50", a.baseURL)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("pagbank: failed to create payout request: %w", err)
	}

	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")

	resp, err := a.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("pagbank: payout request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("pagbank: payout returned HTTP %d: %s", resp.StatusCode, string(body))
	}

	var rawItems []PagBankPayoutItem
	if err := json.NewDecoder(resp.Body).Decode(&rawItems); err != nil {
		return nil, fmt.Errorf("pagbank: failed to decode payout response: %w", err)
	}

	hundred := decimal.NewFromInt(100)
	payouts := make([]domain.PayoutSchedule, 0, len(rawItems))
	for _, item := range rawItems {
		pDate, err := time.Parse("2006-01-02", item.ScheduledDate)
		if err != nil {
			pDate = time.Now().UTC()
		}

		payouts = append(payouts, domain.PayoutSchedule{
			Acquirer:               domain.AcquirerPagBank,
			PayoutID:               item.ID,
			ExpectedSettlementDate: pDate,
			GrossAmount:            decimal.NewFromInt(item.Amount).DivRound(hundred, 2),
			FeeAmount:              decimal.NewFromInt(item.Fee).DivRound(hundred, 2),
			NetAmount:              decimal.NewFromInt(item.NetAmount).DivRound(hundred, 2),
			AssociatedNSUs:         item.ChargeIDs,
		})
	}

	return payouts, nil
}

// CompleteSale looks for the customer in the order of the charge, the only place where PagBank tells it. The
// sale does not depend on it: without an answer, it goes on without a customer.
func (a *Adapter) CompleteSale(ctx context.Context, creds *domain.ConnectionCredentials, sale *domain.Sale) error {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "pagbank.complete_sale")
	defer span.End()

	if sale.Customer != nil || sale.TID == "" || usesEDI(creds) {
		return nil
	}
	endpoint := a.baseURL + "/orders?charge_id=" + url.QueryEscape(sale.TID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return fmt.Errorf("pagbank: failed to create order request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+a.getToken(creds))
	req.Header.Set("Accept", "application/json")

	resp, err := a.httpClient.Do(req)
	if err != nil {
		log.Printf("pagbank: customer of charge %s not read: %v", sale.TID, err)
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode != http.StatusNotFound { // not every charge comes from an order
			log.Printf("pagbank: customer of charge %s not read: HTTP %d", sale.TID, resp.StatusCode)
		}
		return nil
	}

	// The documentation does not show the answer: accept the order itself or a list with it.
	var found struct {
		PagBankOrder
		Orders []PagBankOrder `json:"orders"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&found); err != nil {
		log.Printf("pagbank: customer of charge %s not read: %v", sale.TID, err)
		return nil
	}
	order := found.PagBankOrder
	if len(found.Orders) > 0 {
		order = found.Orders[0]
	}
	sale.Customer = order.Customer.normalize()
	return nil
}

// ParseWebhook processes inbound PagBank notification webhooks.
// PagBank signs each notification with "x-authenticity-token": the hex SHA-256 of
// "<account token>-<raw body>". Requests without a valid token are rejected.
func (a *Adapter) ParseWebhook(ctx context.Context, creds *domain.ConnectionCredentials, headers map[string]string, body []byte) (*domain.WebhookEvent, error) {
	token := ""
	if creds != nil {
		token = a.getToken(creds)
	}
	if token == "" {
		return nil, fmt.Errorf("pagbank: connection has no token configured: %w", domain.ErrWebhookUnauthorized)
	}
	signed := make([]byte, 0, len(token)+1+len(body))
	signed = append(signed, token...)
	signed = append(signed, '-')
	signed = append(signed, body...)
	if !webhookauth.MatchDigest(webhookauth.Header(headers, "X-Authenticity-Token"), webhookauth.SHA256(signed)) {
		return nil, fmt.Errorf("pagbank: %w", domain.ErrWebhookUnauthorized)
	}

	// PagBank notifies the whole order, with its charges inside. A charge alone is accepted too.
	var order PagBankOrder
	if err := json.Unmarshal(body, &order); err != nil {
		return nil, fmt.Errorf("pagbank: invalid webhook JSON body: %w", err)
	}
	var charge PagBankCharge
	if len(order.Charges) > 0 {
		charge = order.mainCharge()
	} else if err := json.Unmarshal(body, &charge); err != nil {
		return nil, fmt.Errorf("pagbank: invalid webhook JSON body: %w", err)
	}

	eventType := webhookEventType(charge.Status)
	if eventType == domain.WebhookEventIgnored {
		return &domain.WebhookEvent{Type: eventType, RawEvent: string(body)}, nil
	}
	sale, err := NormalizeSale(&charge, "", "")
	if err != nil {
		return nil, fmt.Errorf("pagbank: failed to parse webhook sale: %w", err)
	}

	sale.Customer = order.Customer.normalize()

	return &domain.WebhookEvent{
		Type:     eventType,
		RawEvent: string(body),
		Sale:     sale,
	}, nil
}

// webhookEventType maps a PagBank charge status to the plugin's webhook event type.
func webhookEventType(status string) string {
	switch strings.ToUpper(strings.TrimSpace(status)) {
	case "CANCELED", "CANCELLED":
		return domain.WebhookEventSaleCancelled
	case "CHARGEBACK", "CHARGEBACK_DEBITED":
		return domain.WebhookEventChargeback
	case "PAID", "AUTHORIZED":
		return domain.WebhookEventSaleCreated
	default: // waiting, in analysis, declined
		return domain.WebhookEventIgnored
	}
}
