package midaz

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newReversalTestClient(t *testing.T, wantPath string, status int, body string) *Client {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, wantPath, r.URL.Path)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(ts.Close)
	return NewClient(Options{TransactionURL: ts.URL}, ts.Client())
}

func TestMidazClient_CancelTransaction(t *testing.T) {
	path := "/v1/organizations/org_1/ledgers/led_1/transactions/tx_1/cancel"

	t.Run("cancelled", func(t *testing.T) {
		c := newReversalTestClient(t, path, http.StatusCreated, `{"id":"tx_1","status":{"code":"CANCELED"}}`)
		require.NoError(t, c.CancelTransaction(context.Background(), "org_1", "led_1", "tx_1"))
	})

	t.Run("not pending maps to domain error", func(t *testing.T) {
		c := newReversalTestClient(t, path, http.StatusUnprocessableEntity, `{"code":"0099","title":"Transaction Not Pending"}`)
		err := c.CancelTransaction(context.Background(), "org_1", "led_1", "tx_1")
		assert.ErrorIs(t, err, domain.ErrMidazTransactionNotPending)
	})

	t.Run("other errors are returned as is", func(t *testing.T) {
		c := newReversalTestClient(t, path, http.StatusInternalServerError, `{"code":"0046"}`)
		err := c.CancelTransaction(context.Background(), "org_1", "led_1", "tx_1")
		require.Error(t, err)
		assert.NotErrorIs(t, err, domain.ErrMidazTransactionNotPending)
	})
}

func TestMidazClient_RevertTransaction(t *testing.T) {
	path := "/v1/organizations/org_1/ledgers/led_1/transactions/tx_1/revert"

	t.Run("reverted returns new id", func(t *testing.T) {
		c := newReversalTestClient(t, path, http.StatusCreated, `{"id":"tx_rev"}`)
		id, err := c.RevertTransaction(context.Background(), "org_1", "led_1", "tx_1")
		require.NoError(t, err)
		assert.Equal(t, "tx_rev", id)
	})

	t.Run("already reverted", func(t *testing.T) {
		c := newReversalTestClient(t, path, http.StatusBadRequest, `{"code":"0087"}`)
		_, err := c.RevertTransaction(context.Background(), "org_1", "led_1", "tx_1")
		assert.ErrorIs(t, err, domain.ErrMidazTransactionAlreadyReverted)
	})

	t.Run("not approved", func(t *testing.T) {
		c := newReversalTestClient(t, path, http.StatusUnprocessableEntity, `{"code":"0099"}`)
		_, err := c.RevertTransaction(context.Background(), "org_1", "led_1", "tx_1")
		assert.ErrorIs(t, err, domain.ErrMidazTransactionNotPending)
	})
}
