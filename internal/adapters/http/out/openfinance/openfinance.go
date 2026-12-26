// Package openfinance talks to the Open Finance plugin.
package openfinance

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	libCommons "github.com/LerianStudio/lib-commons/v2/commons"
)

// Repository provides an interface for the calls to the Open Finance plugin.
//
//go:generate go run go.uber.org/mock/mockgen@v0.6.0 -source=openfinance.go -destination=openfinance_mock.go -package=openfinance
type Repository interface {
	// MarkTransactionProcessed tells which Midaz transaction wrote off the sales a bank deposit paid.
	MarkTransactionProcessed(ctx context.Context, bankTxID, midazTxCode string) error
}

// Client is the implementation of Repository over HTTP.
type Client struct {
	url        string
	token      string
	httpClient *http.Client
}

// NewClient returns a Client. Without a url it has nobody to tell, and without an httpClient it uses its own.
func NewClient(url, token string, httpClient *http.Client) *Client {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 10 * time.Second}
	}

	return &Client{url: url, token: token, httpClient: httpClient}
}

type markProcessedRequest struct {
	BankTransactionID    string `json:"bankTransactionId"`
	MidazTransactionCode string `json:"midazTransactionCode"`
	Status               string `json:"status"`
}

func (c *Client) MarkTransactionProcessed(ctx context.Context, bankTxID, midazTxCode string) error {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "openfinance.mark_transaction_processed")
	defer span.End()

	if c.url == "" {
		return nil
	}

	payload := markProcessedRequest{
		BankTransactionID:    bankTxID,
		MidazTransactionCode: midazTxCode,
		Status:               "SETTLED_VIA_RECEIVABLES",
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("openfinance_client: failed to marshal payload: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url+"/v1/internal/transactions/mark-processed", bytes.NewBuffer(bodyBytes))
	if err != nil {
		return fmt.Errorf("openfinance_client: failed to create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if c.token == "" {
		return errors.New("openfinance_client: INTERNAL_API_TOKEN is not configured")
	}
	req.Header.Set("Authorization", "Bearer "+c.token)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("openfinance_client: mark-processed request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("openfinance_client: unexpected response status HTTP %d", resp.StatusCode)
	}

	return nil
}
