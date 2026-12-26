package openfinance

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOpenFinanceClient_SendsInternalToken(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/v1/internal/transactions/mark-processed", r.URL.Path)
		assert.Equal(t, "Bearer internal-token-0123456789abcdef0123", r.Header.Get("Authorization"))
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	require.NoError(t, NewClient(ts.URL, "internal-token-0123456789abcdef0123", ts.Client()).MarkTransactionProcessed(context.Background(), "btx_1", "MDZ_1"))
}

func TestOpenFinanceClient_RefusesWithoutToken(t *testing.T) {
	called := false
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true }))
	defer ts.Close()

	assert.Error(t, NewClient(ts.URL, "", ts.Client()).MarkTransactionProcessed(context.Background(), "btx_1", "MDZ_1"))
	assert.False(t, called)
}
