// Package in is what the gateway, the other services and the acquirers can call.
package in

import (
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	libCommons "github.com/LerianStudio/lib-commons/v2/commons"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
	"github.com/gofiber/fiber/v2"
	"github.com/google/uuid"
)

const invalidJSON = "invalid request body JSON"

var statuses = map[domain.Kind]int{
	domain.KindInvalid:       http.StatusBadRequest,
	domain.KindUnauthorized:  http.StatusUnauthorized,
	domain.KindNotFound:      http.StatusNotFound,
	domain.KindConflict:      http.StatusConflict,
	domain.KindUnprocessable: http.StatusUnprocessableEntity,
}

// WithError is the error handler of the app. What is not a refusal is logged, and the caller only learns that it failed.
func WithError(c *fiber.Ctx, err error) error {
	var routing *fiber.Error
	if errors.As(err, &routing) && routing.Code < http.StatusInternalServerError {
		return fail(c, routing.Code, http.StatusText(routing.Code))
	}

	status, message := failure(c, err, http.StatusInternalServerError)

	return fail(c, status, message)
}

func fail(c *fiber.Ctx, status int, message string) error {
	return c.Status(status).JSON(fiber.Map{"error": message})
}

// failure turns an error into the status and the message of the answer. Errors it does not recognise get the fallback status.
// What the database or another service said is logged, never answered.
func failure(c *fiber.Ctx, err error, fallback int) (int, string) {
	var (
		refusal      *domain.Error
		fromDatabase interface{ SQLState() string }
	)

	status, message := fallback, err.Error()

	switch {
	case errors.As(err, &refusal):
		return statuses[refusal.Kind], message
	case errors.As(err, &fromDatabase) && strings.HasPrefix(fromDatabase.SQLState(), "22"): // data exception: the caller's value does not fit
		status, message = http.StatusBadRequest, "the request has an invalid value"
	case fromDatabase != nil:
		status, message = http.StatusInternalServerError, "internal error"
	case errors.Is(err, domain.ErrMidazUnavailable), unreachable(err):
		status, message = http.StatusBadGateway, "a service this request depends on is unavailable, try again"
	case fallback == http.StatusInternalServerError:
		message = "internal error"
	default:
		return status, message
	}

	libCommons.NewLoggerFromContext(c.UserContext()).Errorf("%s %s: %v", c.Method(), c.Path(), err)

	return status, message
}

// orUnprocessable answers 422 to an error nobody recognises, with its text: it is what Midaz or the acquirer refused.
func orUnprocessable(c *fiber.Ctx, err error) error {
	status, message := failure(c, err, http.StatusUnprocessableEntity)

	return fail(c, status, message)
}

// unreachable tells whether a call to another service got no answer.
func unreachable(err error) bool {
	var (
		call    *url.Error
		network *net.OpError
	)

	return errors.As(err, &call) && (call.Timeout() || errors.As(err, &network) || errors.Is(err, io.EOF))
}

// decode reads the JSON body.
func decode(c *fiber.Ctx, into any) error {
	if err := c.BodyParser(into); err != nil {
		return domain.Invalid(invalidJSON)
	}

	return nil
}

func isUUID(id string) bool { return uuid.Validate(id) == nil }

// queryUUID reads an optional id.
func queryUUID(c *fiber.Ctx, name string) (string, error) {
	value := strings.TrimSpace(c.Query(name))
	if value == "" {
		return "", nil
	}

	id, err := uuid.Parse(value)
	if err != nil {
		return "", domain.Invalid(name + " must be a UUID")
	}

	return id.String(), nil
}

// queryDay reads an optional day.
func queryDay(c *fiber.Ctx, name string) (*time.Time, error) {
	value := strings.TrimSpace(c.Query(name))
	if value == "" {
		return nil, nil
	}

	day, err := time.Parse(time.DateOnly, value)
	if err != nil {
		return nil, domain.Invalid(name + " must be YYYY-MM-DD")
	}

	return &day, nil
}

// queryDays reads two optional days.
func queryDays(c *fiber.Ctx, from, to string) (start, end *time.Time, err error) {
	if start, err = queryDay(c, from); err != nil {
		return nil, nil, err
	}

	if end, err = queryDay(c, to); err != nil {
		return nil, nil, err
	}

	return start, end, nil
}

// queryInstallmentStatus reads the optional status of an installment.
func queryInstallmentStatus(c *fiber.Ctx) (*domain.InstallmentStatus, error) {
	value := strings.TrimSpace(c.Query("status"))
	if value == "" {
		return nil, nil
	}

	status := domain.InstallmentStatus(strings.ToUpper(value))
	if !status.Valid() {
		return nil, domain.Invalid("unknown status")
	}

	return &status, nil
}

// queryAcquirer reads the optional name of an acquirer.
func queryAcquirer(c *fiber.Ctx) *domain.AcquirerType {
	value := strings.TrimSpace(c.Query("acquirer"))
	if value == "" {
		return nil
	}

	acquirer := domain.AcquirerType(strings.ToUpper(value))

	return &acquirer
}
