// Package endpoints calls every route of the plugin through the real handlers, services and repository, on the Postgres in
// TEST_DATABASE_URL. Only what is outside the plugin is faked, over HTTP: Midaz, Open Finance and the acquirers.
package endpoints

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	libLog "github.com/LerianStudio/lib-commons/v2/commons/log"
	libOpentelemetry "github.com/LerianStudio/lib-commons/v2/commons/opentelemetry"
	httpIn "github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/http/in"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/http/out/midaz"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/http/out/openfinance"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/postgres"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/providers"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/providers/aditum"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/providers/pagbank"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/providers/sumup"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/bootstrap"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/crypto"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/services/command"
	"github.com/gofiber/fiber/v2"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

const (
	internalToken = "internal-token-internal-token-inter"
	gatewayToken  = "gateway-token-gateway-token-gateway"
	acquirerKey   = "acquirer-key"
	webhookSecret = "webhook-secret"
)

// outside plays Midaz, Open Finance, SumUp, PagBank and Aditum.
type outside struct {
	mu           sync.Mutex
	accounts     map[string]map[string]any // by id
	transactions map[string]string         // status by id
	sales        []map[string]any          // SumUp history
	down         bool                      // Midaz refuses connections
}

func (o *outside) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	o.mu.Lock()
	defer o.mu.Unlock()
	answer := func(status int, body any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}
	_, rest, isMidaz := strings.Cut(r.URL.Path, "/ledgers/")
	if !isMidaz {
		switch {
		case strings.HasPrefix(r.URL.Path, "/v1/internal/"): // Open Finance
			answer(200, map[string]any{})
		case r.Header.Get("Authorization") != "Bearer "+acquirerKey:
			answer(401, map[string]any{})
		case strings.HasSuffix(r.URL.Path, "/transactions/history"):
			answer(200, map[string]any{"items": o.sales})
		case strings.HasSuffix(r.URL.Path, "/transactions"):
			for _, sale := range o.sales {
				if sale["id"] == r.URL.Query().Get("id") {
					answer(200, sale)
					return
				}
			}
			answer(404, map[string]any{})
		default:
			answer(200, map[string]any{})
		}
		return
	}
	if o.down {
		answer(503, map[string]any{"message": "down"})
		return
	}
	parts := strings.Split(rest, "/")[1:]
	switch {
	case parts[0] == "accounts" && r.Method == "POST":
		var account map[string]any
		_ = json.NewDecoder(r.Body).Decode(&account)
		for _, other := range o.accounts {
			if other["alias"] == account["alias"] {
				answer(409, map[string]any{"code": "0020"})
				return
			}
		}
		account["id"] = uuid.NewString()
		o.accounts[account["id"].(string)] = account
		answer(201, account)
	case parts[0] == "accounts":
		wanted := parts[len(parts)-1]
		for id, account := range o.accounts {
			if id == wanted || account["alias"] == wanted {
				answer(200, account)
				return
			}
		}
		answer(404, map[string]any{})
	case r.Method == "GET":
		answer(200, map[string]any{"id": parts[1], "status": map[string]any{"code": o.transactions[parts[1]]}})
	case len(parts) == 3: // commit, cancel or revert
		o.transactions[parts[1]] = map[string]string{"commit": "APPROVED", "cancel": "CANCELED", "revert": "APPROVED"}[parts[2]]
		answer(201, map[string]any{"id": uuid.NewString()})
	default:
		id := uuid.NewString()
		o.transactions[id] = "PENDING"
		answer(201, map[string]any{"id": id})
	}
}

func (o *outside) setDown(down bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.down = down
}

type env struct {
	*outside
	t      *testing.T
	app    *fiber.App
	db     *sql.DB
	called map[string]bool // "METHOD pattern" of the routes reached
}

func newEnv(t *testing.T) *env {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	admin, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	// A database for each test: the migrations look for their types in every schema of the database.
	name := "t" + strings.ReplaceAll(uuid.NewString(), "-", "")
	_, err = admin.Exec("CREATE DATABASE " + name)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = admin.Exec("DROP DATABASE " + name + " WITH (FORCE)")
		admin.Close()
	})
	address, err := url.Parse(dsn)
	require.NoError(t, err)
	address.Path = "/" + name
	db, err := postgres.ConnectPostgres(address.String())
	require.NoError(t, err)
	t.Cleanup(func() { db.Close() })
	require.NoError(t, postgres.NewMigrator(db, &libLog.NoneLogger{}).MigrateUp(t.Context()))

	world := &outside{accounts: map[string]map[string]any{}, transactions: map[string]string{}}
	server := httptest.NewServer(world)
	t.Cleanup(server.Close)

	encryptor, err := crypto.NewGCMEncryptor(strings.Repeat("ab", 32))
	require.NoError(t, err)

	factory := providers.NewFactory()
	factory.Register(sumup.NewAdapter(server.URL, nil))
	factory.Register(pagbank.NewAdapter(server.URL, nil))
	factory.Register(aditum.NewAdapter(server.URL, server.URL, nil))

	// From here on, the same wiring as cmd/app.
	useCases := bootstrap.NewUseCases(db, bootstrap.Outside{
		Midaz:       midaz.NewClient(midaz.Options{OnboardingURL: server.URL, TransactionURL: server.URL}, nil),
		OpenFinance: openfinance.NewClient(server.URL, internalToken, nil),
		Providers:   factory,
	}, encryptor, command.Options{
		OrganizationID: uuid.NewString(), LedgerID: uuid.NewString(),
		SyncBackfill: 30 * 24 * time.Hour, SyncOverlap: 24 * time.Hour, SyncWindow: 40 * 24 * time.Hour, SyncPageSize: 100,
	})
	logger := &libLog.NoneLogger{}
	telemetry := libOpentelemetry.InitializeTelemetry(&libOpentelemetry.TelemetryConfig{LibraryName: "test", Logger: logger})
	app := bootstrap.NewApp(useCases, httpIn.Tokens{Internal: internalToken, Gateway: gatewayToken}, "http://localhost:8082", logger, telemetry)

	return &env{outside: world, t: t, app: app, db: db, called: map[string]bool{}}
}

type request struct {
	method, path, body string
	company            string // acts for it, through the gateway; empty is an internal service
	headers            map[string]string
}

func (e *env) send(r request) (int, string) {
	e.t.Helper()
	req := httptest.NewRequest(r.method, r.path, bytes.NewBufferString(r.body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+internalToken)
	if r.company != "" {
		req.Header.Set("Authorization", "Bearer "+gatewayToken)
		req.Header.Set("X-Arcv-Company-Id", r.company)
	}
	for name, value := range r.headers {
		req.Header.Set(name, value)
	}
	resp, err := e.app.Test(req, int(20*time.Second/time.Millisecond))
	require.NoError(e.t, err, "%s %s", r.method, r.path)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(e.t, err)
	return resp.StatusCode, string(body)
}

// call requires the status and decodes the answer. pattern is the route as registered.
func (e *env) call(company, method, path, body string, want int) any {
	e.t.Helper()
	return e.with(request{method: method, path: path, body: body, company: company}, want)
}

func (e *env) with(r request, want int) any {
	e.t.Helper()
	status, body := e.send(r)
	require.Equal(e.t, want, status, "%s %s %s: %s", r.method, r.path, r.body, body)
	if status < 300 {
		e.called[r.method+" "+e.pattern(r.method, r.path)] = true
	}
	var out any
	_ = json.Unmarshal([]byte(body), &out)
	return out
}

// pattern finds the registered route a path belongs to.
func (e *env) pattern(method, path string) string {
	path, _, _ = strings.Cut(path, "?")
	parts := strings.Split(strings.TrimSuffix(path, "/"), "/")
	for _, route := range e.routes() {
		itsMethod, pattern, _ := strings.Cut(route, " ")
		itsParts := strings.Split(pattern, "/")
		if itsMethod != method || len(itsParts) != len(parts) {
			continue
		}
		same := true
		for i := range parts {
			same = same && (itsParts[i] == parts[i] || strings.HasPrefix(itsParts[i], ":"))
		}
		if same {
			return pattern
		}
	}
	e.t.Fatalf("no route for %s %s", method, path)
	return ""
}

// routes lists what the plugin answers to, fixed paths before the ones with parameters.
func (e *env) routes() []string {
	var fixed, open []string
	for _, r := range e.app.GetRoutes(true) {
		if r.Method == http.MethodHead {
			continue
		}
		route := r.Method + " " + strings.TrimSuffix(r.Path, "/")
		if strings.Contains(route, ":") {
			open = append(open, route)
		} else {
			fixed = append(fixed, route)
		}
	}
	return append(fixed, open...)
}

func field(m any, name string) string {
	value, _ := m.(map[string]any)[name].(string)
	return value
}

func digest(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func signed(body string) string {
	mac := hmac.New(sha256.New, []byte(webhookSecret))
	mac.Write([]byte(body))
	return hex.EncodeToString(mac.Sum(nil))
}

func basic(text string) string { return "Basic " + base64.StdEncoding.EncodeToString([]byte(text)) }

func quoted(format string, args ...any) string { return fmt.Sprintf(format, args...) }
