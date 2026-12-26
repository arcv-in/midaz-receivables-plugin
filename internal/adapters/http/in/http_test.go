package in

import (
	"fmt"
	"io"
	"net"
	"net/url"
	"testing"

	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
	"github.com/gofiber/fiber/v2"
	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
)

// TestFailures tests which errors the caller can read. What the database or another service said is only logged.
func TestFailures(t *testing.T) {
	const (
		unavailable = `{"error":"a service this request depends on is unavailable, try again"}`
		internal    = `{"error":"internal error"}`
	)

	refused := &net.OpError{Op: "dial", Err: errDown}

	for name, tc := range map[string]struct {
		err    error
		status int
		body   string
	}{
		"invalid":              {domain.Invalid("bad day"), 400, `{"error":"bad day"}`},
		"unauthorized":         {domain.ErrWebhookUnauthorized, 401, fmt.Sprintf(`{"error":%q}`, domain.ErrWebhookUnauthorized)},
		"wrapped refusal":      {fmt.Errorf("sale 1: %w", domain.ErrSaleNotFound), 404, fmt.Sprintf(`{"error":"sale 1: %s"}`, domain.ErrSaleNotFound)},
		"value does not fit":   {&pq.Error{Code: "22003", Message: "password=secret"}, 400, `{"error":"the request has an invalid value"}`},
		"database":             {&pq.Error{Code: "42P01", Message: "password=secret"}, 500, internal},
		"midaz down":           {fmt.Errorf("%w: password=secret", domain.ErrMidazUnavailable), 502, unavailable},
		"another service down": {&url.Error{Op: "Post", URL: "http://password=secret", Err: refused}, 502, unavailable},
		"hung up":              {&url.Error{Op: "Post", URL: "http://x", Err: io.EOF}, 502, unavailable},
		"bad address":          {&url.Error{Op: "parse", URL: "password=secret", Err: errDown}, 500, internal},
		"anything else":        {errDown, 500, internal},
		"fiber fails":          {fiber.ErrInternalServerError, 500, internal},
	} {
		t.Run(name, func(t *testing.T) {
			s := ready(t)
			s.sales.EXPECT().FindAll(whatever, whatever).Return(nil, nil, tc.err)

			status, body := s.person("GET", "/v1/sales", "")
			assert.Equal(t, tc.status, status)
			assert.JSONEq(t, tc.body, body)
		})
	}
}
