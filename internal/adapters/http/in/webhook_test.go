package in

import (
	"context"
	"testing"

	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
	"github.com/stretchr/testify/assert"
)

// TestReceiveWebhook tests that the acquirer gets the headers and the body as they came, because it signs them, and needs no token.
func TestReceiveWebhook(t *testing.T) {
	s := ready(t)
	s.acquirer.EXPECT().ParseWebhook(whatever, whatever, whatever, whatever).
		DoAndReturn(func(_ context.Context, creds *domain.ConnectionCredentials, headers map[string]string, body []byte) (*domain.WebhookEvent, error) {
			assert.Equal(t, "key", creds.APIKey)
			assert.Equal(t, "signed", headers["X-Signature"])
			assert.Equal(t, `{"id": 1}`, string(body))

			return &domain.WebhookEvent{Type: domain.WebhookEventIgnored}, nil
		})

	status, body := s.send("POST", "/v1/webhooks/sumup/"+connectionA, `{"id": 1}`, map[string]string{"X-Signature": "signed"})
	assert.Equal(t, 200, status)
	assert.JSONEq(t, `{"status":"processed","event":"IGNORED"}`, body)

	s.acquirer.EXPECT().ParseWebhook(whatever, whatever, whatever, whatever).Return(nil, domain.ErrWebhookUnauthorized)

	status, _ = s.send("POST", "/v1/webhooks/sumup/"+connectionA, "{}", nil)
	assert.Equal(t, 401, status)

	for _, path := range []string{"/v1/webhooks/pagbank/" + connectionA, "/v1/webhooks/aditum/" + missing, "/v1/webhooks/sumup/1"} {
		status, body = s.send("POST", path, "{}", nil)
		assert.Equal(t, 404, status, path)
		assert.JSONEq(t, `{"error":"connection not found"}`, body)
	}
}
