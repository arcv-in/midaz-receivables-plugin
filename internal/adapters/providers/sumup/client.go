package sumup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	libCommons "github.com/LerianStudio/lib-commons/v2/commons"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/providers/webhookauth"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
	"github.com/shopspring/decimal"
)

var (
	ErrMissingAPIKey = errors.New("sumup: api_key is required in credentials")
)

type Adapter struct {
	baseURL    string
	httpClient *http.Client
}

func NewAdapter(baseURL string, httpClient *http.Client) *Adapter {
	if baseURL == "" {
		baseURL = "https://api.sumup.com"
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 30 * time.Second}
	}
	return &Adapter{
		baseURL:    baseURL,
		httpClient: httpClient,
	}
}

func (a *Adapter) Type() domain.AcquirerType {
	return domain.AcquirerSumUp
}

// ValidateCredentials checks API connectivity by querying the merchant profile.
func (a *Adapter) ValidateCredentials(ctx context.Context, creds *domain.ConnectionCredentials) error {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "sumup.validate_credentials")
	defer span.End()

	if creds.APIKey == "" {
		return ErrMissingAPIKey
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.baseURL+"/v0.1/me", nil)
	if err != nil {
		return fmt.Errorf("sumup: failed to create validation request: %w", err)
	}

	req.Header.Set("Authorization", "Bearer "+creds.APIKey)
	req.Header.Set("Accept", "application/json")

	resp, err := a.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("sumup: validation request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return fmt.Errorf("sumup: invalid credentials (HTTP %d)", resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("sumup: unexpected validation status code: %d", resp.StatusCode)
	}

	return nil
}

// maxHistoryPages bounds how many pages a single FetchSales call follows, so a
// malformed "next" link can never loop forever.
const maxHistoryPages = 1000

// FetchSales retrieves card sales from SumUp inside [filter.StartDate, filter.EndDate),
// following the history "next" links until every page of the window has been read.
// filter.Limit is the page size.
func (a *Adapter) FetchSales(ctx context.Context, creds *domain.ConnectionCredentials, filter domain.SalesFilter) ([]domain.Sale, error) {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "sumup.fetch_sales")
	defer span.End()

	if creds.APIKey == "" {
		return nil, ErrMissingAPIKey
	}

	pageSize := filter.Limit
	if pageSize <= 0 || pageSize > 100 {
		pageSize = 100
	}

	query := url.Values{}
	query.Set("order", "ascending")
	query.Set("limit", strconv.Itoa(pageSize))
	if !filter.StartDate.IsZero() {
		query.Set("oldest_time", filter.StartDate.UTC().Format(time.RFC3339))
	}
	if !filter.EndDate.IsZero() {
		query.Set("newest_time", filter.EndDate.UTC().Format(time.RFC3339))
	}
	rawQuery := query.Encode()

	sales := make([]domain.Sale, 0)
	for page := 1; ; page++ {
		if page > maxHistoryPages {
			return nil, fmt.Errorf("sumup: transaction history exceeded %d pages; narrow the sync window", maxHistoryPages)
		}

		hist, err := a.fetchHistoryPage(ctx, creds.APIKey, rawQuery)
		if err != nil {
			return nil, fmt.Errorf("sumup: page %d: %w", page, err)
		}

		for i := range hist.Items {
			item := &hist.Items[i]
			if item.Status != "SUCCESSFUL" {
				continue
			}
			sale, err := NormalizeSale(item, "", "")
			if err != nil {
				return nil, fmt.Errorf("sumup: failed to normalize transaction %s: %w", item.ID, err)
			}
			sales = append(sales, *sale)
		}

		next := hist.nextQuery()
		if next == "" || len(hist.Items) == 0 {
			break
		}
		rawQuery = strings.TrimPrefix(next, "?")
	}

	return sales, nil
}

// CompleteSale reads the full transaction, the only place where SumUp sends the fee, the card brand and
// whether it was debit or credit.
func (a *Adapter) CompleteSale(ctx context.Context, creds *domain.ConnectionCredentials, sale *domain.Sale) error {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "sumup.complete_sale")
	defer span.End()

	if creds.APIKey == "" {
		return ErrMissingAPIKey
	}
	if sale.TID == "" {
		return errors.New("sumup: sale has no transaction id")
	}

	endpoint := fmt.Sprintf("%s/v0.1/me/transactions?id=%s", a.baseURL, url.QueryEscape(sale.TID))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return fmt.Errorf("sumup: failed to create transaction request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+creds.APIKey)
	req.Header.Set("Accept", "application/json")

	resp, err := a.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("sumup: transaction request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("sumup: transaction %s returned HTTP %d", sale.TID, resp.StatusCode)
	}

	var tx SumUpTransaction
	if err := json.NewDecoder(resp.Body).Decode(&tx); err != nil {
		return fmt.Errorf("sumup: failed to decode transaction %s: %w", sale.TID, err)
	}
	full, err := NormalizeSale(&tx, sale.ConnectionID, sale.ReceivablesAccountID)
	if err != nil {
		return err
	}
	// Another sale here would book the wrong amount under this NSU.
	if full.NSU != sale.NSU || !full.GrossAmount.Equal(sale.GrossAmount) {
		return fmt.Errorf("sumup: transaction %s does not match the one in the history", sale.TID)
	}
	*sale = *full
	return nil
}

func (a *Adapter) fetchHistoryPage(ctx context.Context, apiKey, rawQuery string) (*SumUpHistoryResponse, error) {
	endpoint := fmt.Sprintf("%s/v0.1/me/transactions/history?%s", a.baseURL, rawQuery)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create fetch sales request: %w", err)
	}

	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Accept", "application/json")

	resp, err := a.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch sales request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("fetch sales returned HTTP %d: %s", resp.StatusCode, string(body))
	}

	var hist SumUpHistoryResponse
	if err := json.NewDecoder(resp.Body).Decode(&hist); err != nil {
		return nil, fmt.Errorf("failed to decode sales response: %w", err)
	}

	return &hist, nil
}

// FetchPayoutSchedule retrieves scheduled bank payouts from SumUp.
func (a *Adapter) FetchPayoutSchedule(ctx context.Context, creds *domain.ConnectionCredentials, filter domain.PayoutFilter) ([]domain.PayoutSchedule, error) {
	if creds.APIKey == "" {
		return nil, ErrMissingAPIKey
	}

	endpoint := fmt.Sprintf("%s/v0.1/me/payouts?limit=50", a.baseURL)
	if !filter.StartDate.IsZero() {
		endpoint += "&start_date=" + filter.StartDate.Format("2006-01-02")
	}
	if !filter.EndDate.IsZero() {
		endpoint += "&end_date=" + filter.EndDate.Format("2006-01-02")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("sumup: failed to create payout request: %w", err)
	}

	req.Header.Set("Authorization", "Bearer "+creds.APIKey)
	req.Header.Set("Accept", "application/json")

	resp, err := a.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("sumup: payout request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("sumup: payout returned HTTP %d: %s", resp.StatusCode, string(body))
	}

	var rawItems []SumUpPayoutItem
	if err := json.NewDecoder(resp.Body).Decode(&rawItems); err != nil {
		return nil, fmt.Errorf("sumup: failed to decode payout response: %w", err)
	}

	payouts := make([]domain.PayoutSchedule, 0, len(rawItems))
	for _, item := range rawItems {
		pDate, err := time.Parse("2006-01-02", item.Date)
		if err != nil {
			pDate = time.Now().UTC()
		}

		payouts = append(payouts, domain.PayoutSchedule{
			Acquirer:               domain.AcquirerSumUp,
			PayoutID:               item.ID,
			ExpectedSettlementDate: pDate,
			GrossAmount:            decimal.NewFromFloat(item.Amount),
			FeeAmount:              decimal.NewFromFloat(item.Fee),
			NetAmount:              decimal.NewFromFloat(item.NetAmount),
			AssociatedNSUs:         item.TransactionIDs,
		})
	}

	return payouts, nil
}

// ParseWebhook processes inbound SumUp webhook events.
// The request must carry "X-Payload-Signature": HMAC-SHA256 of the raw body keyed
// by the connection's webhook secret. Connections without a webhook secret
// cannot receive webhooks (fail closed).
func (a *Adapter) ParseWebhook(ctx context.Context, creds *domain.ConnectionCredentials, headers map[string]string, body []byte) (*domain.WebhookEvent, error) {
	if creds == nil || creds.WebhookSecret == "" {
		return nil, fmt.Errorf("sumup: connection has no webhook_secret configured: %w", domain.ErrWebhookUnauthorized)
	}
	signature := webhookauth.Header(headers, "X-Payload-Signature")
	if !webhookauth.MatchDigest(signature, webhookauth.HMACSHA256(creds.WebhookSecret, body)) {
		return nil, fmt.Errorf("sumup: %w", domain.ErrWebhookUnauthorized)
	}

	var tx SumUpTransaction
	if err := json.Unmarshal(body, &tx); err != nil {
		return nil, fmt.Errorf("sumup: invalid webhook JSON body: %w", err)
	}

	sale, err := NormalizeSale(&tx, "", "")
	if err != nil {
		return nil, fmt.Errorf("sumup: failed to parse webhook sale: %w", err)
	}

	return &domain.WebhookEvent{
		Type:     webhookEventType(tx.Status),
		RawEvent: string(body),
		Sale:     sale,
	}, nil
}

// webhookEventType maps a SumUp transaction status to the plugin's webhook event type.
func webhookEventType(status string) string {
	switch strings.ToUpper(strings.TrimSpace(status)) {
	case "CANCELLED", "CANCELED", "REFUNDED":
		return domain.WebhookEventSaleCancelled
	case "CHARGEBACK", "CHARGE_BACK":
		return domain.WebhookEventChargeback
	default:
		return domain.WebhookEventSaleCreated
	}
}
