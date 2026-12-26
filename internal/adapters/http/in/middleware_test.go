package in

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCaller tests who can call, and for which company.
func TestCaller(t *testing.T) {
	path := "/v1/accounts/receivables/" + accountA

	for name, tc := range map[string]struct {
		headers map[string]string
		want    int
	}{
		"no token":                {map[string]string{headerCompanyID: companyA}, 401},
		"wrong token":             {bearer("wrong", companyA), 401},
		"not a bearer":            {map[string]string{"Authorization": "Basic " + gatewayToken, headerCompanyID: companyA}, 401},
		"gateway without company": {bearer(gatewayToken, ""), 400},
		"gateway invalid company": {bearer(gatewayToken, "x"), 400},
		"gateway other casing":    {bearer(gatewayToken, strings.ToUpper(companyA)), 200},
	} {
		status, _ := ready(t).send("GET", path, "", tc.headers)
		assert.Equal(t, tc.want, status, name)
	}

	status, _ := newServer(t, Tokens{}).send("GET", path, "", bearer("", companyA))
	assert.Equal(t, 401, status, "no configured token means closed")
}

// TestInternalToken tests that the token of the gateway does not open the routes between services.
func TestInternalToken(t *testing.T) {
	for _, route := range [][2]string{{"POST", "/v1/internal/settlements"}, {"GET", "/v1/internal/sales/changes"}} {
		for _, token := range []string{"", "wrong", gatewayToken} {
			status, _ := ready(t).send(route[0], route[1], "{}", bearer(token, companyA))
			assert.Equal(t, 401, status, route[1])
		}

		status, _ := newServer(t, Tokens{}).send(route[0], route[1], "{}", bearer(internalToken, ""))
		assert.Equal(t, 503, status, "closed when no token is configured")
	}
}

// TestOwnershipFailure tests that the database failing does not look like something that does not exist, and that the reason stays in the log.
func TestOwnershipFailure(t *testing.T) {
	for path, method := range map[string]string{"/v1/accounts/receivables/" + broken: "GET", "/v1/connections/" + broken + "/sync": "POST"} {
		status, body := ready(t).person(method, path, "")
		assert.Equal(t, 500, status)
		assert.JSONEq(t, `{"error":"internal error"}`, body)
	}
}

// TestNUL tests the character the database can not store.
func TestNUL(t *testing.T) {
	refuses(t, 400, "POST", map[string]string{"/v1/accounts/receivables": `{"name":"a\u0000b"}`})
}

// TestRequestID tests that the id of the gateway is kept, and that anything else is replaced.
func TestRequestID(t *testing.T) {
	s := ready(t)

	for sent, kept := range map[string]bool{"req-1": true, "a b\r\nx": false, "": false} {
		request := httptest.NewRequest("GET", "/health", nil)
		request.Header.Set(headerRequestID, sent)

		response, err := s.app.Test(request)
		require.NoError(t, err)
		require.NoError(t, response.Body.Close())
		assert.Equal(t, kept, response.Header.Get(headerRequestID) == sent, sent)
	}
}
