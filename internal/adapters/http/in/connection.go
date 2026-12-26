package in

import (
	"bytes"
	"io"
	"net/http"
	"time"

	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/services/command"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/services/query"
	"github.com/gofiber/fiber/v2"
)

// ConnectionHandler answers the routes of the connections to the acquirers.
type ConnectionHandler struct {
	Command *command.UseCase
	Query   *query.UseCase
}

// CreateConnection connects an acquirer to a receivables account.
func (h *ConnectionHandler) CreateConnection(c *fiber.Ctx) error {
	var input command.CreateConnectionInput
	if err := decode(c, &input); err != nil {
		return err
	}

	input.ReceivablesAccountID = c.Params("id")

	conn, err := h.Command.CreateConnection(c.UserContext(), input)
	if err != nil {
		return orUnprocessable(c, err)
	}

	return c.Status(http.StatusCreated).JSON(conn)
}

// GetConnections lists the connections of a receivables account.
func (h *ConnectionHandler) GetConnections(c *fiber.Ctx) error {
	connections, err := h.Query.GetConnections(c.UserContext(), c.Params("id"))
	if err != nil {
		return err
	}

	return c.JSON(connections)
}

// GetOverviews lists the connections of the caller with what each one still has to pay.
func (h *ConnectionHandler) GetOverviews(c *fiber.Ctx) error {
	items, err := h.Query.GetConnectionOverviews(c.UserContext(), callerCompany(c))
	if err != nil {
		return err
	}

	return c.JSON(fiber.Map{"items": items, "count": len(items)})
}

// ReplaceSecret swaps the key of a connection, for when the acquirer revoked or expired it.
func (h *ConnectionHandler) ReplaceSecret(c *fiber.Ctx) error {
	var input struct {
		Secret string `json:"secret"`
	}
	if err := decode(c, &input); err != nil {
		return err
	}

	if err := h.Command.ReplaceSecret(c.UserContext(), c.Params("id"), input.Secret); err != nil {
		return orUnprocessable(c, err)
	}

	return c.SendStatus(http.StatusNoContent)
}

// Disconnect stops reading an acquirer and erases its key. The sales already booked stay.
func (h *ConnectionHandler) Disconnect(c *fiber.Ctx) error {
	if err := h.Command.Disconnect(c.UserContext(), c.Params("id")); err != nil {
		return orUnprocessable(c, err)
	}

	return c.SendStatus(http.StatusNoContent)
}

// ReplaceAgreedRates stores the table of rates the merchant agreed with the acquirer, replacing the old one.
func (h *ConnectionHandler) ReplaceAgreedRates(c *fiber.Ctx) error {
	var input struct {
		Rates []domain.AgreedRate `json:"rates"`
	}
	if err := decode(c, &input); err != nil {
		return err
	}

	if err := h.Command.ReplaceAgreedRates(c.UserContext(), c.Params("id"), input.Rates); err != nil {
		return err
	}

	return c.SendStatus(http.StatusNoContent)
}

// ReplaceReversalRule stores when the acquirer gives the fee of an undone sale back.
func (h *ConnectionHandler) ReplaceReversalRule(c *fiber.Ctx) error {
	var rule domain.ReversalRule
	if err := decode(c, &rule); err != nil {
		return err
	}

	if err := h.Command.ReplaceReversalRule(c.UserContext(), c.Params("id"), rule); err != nil {
		return err
	}

	return c.SendStatus(http.StatusNoContent)
}

// SyncSales runs the same incremental sync as the background worker, right now.
func (h *ConnectionHandler) SyncSales(c *fiber.Ctx) error {
	result, err := h.Command.SyncSales(c.UserContext(), c.Params("id"))
	if err != nil {
		fallback := http.StatusBadGateway // the sync started, so what stopped it is usually the acquirer or Midaz
		if result == nil {
			fallback = http.StatusInternalServerError
		}

		return failConnection(c, err, fallback, result)
	}

	answer := fiber.Map{
		"status":         "success",
		"connection_id":  result.ConnectionID,
		"sales_fetched":  result.Fetched,
		"sales_ingested": result.Ingested,
		"sales_skipped":  result.Skipped,
		"window_start":   result.Window.Start.Format(time.RFC3339),
		"window_end":     result.Window.End.Format(time.RFC3339),
	}

	if result.SyncedUntil != nil {
		answer["last_sync_at"] = result.SyncedUntil.Format(time.RFC3339)
	}

	return c.JSON(answer)
}

// ImportEdi applies an Aditum EDI 3.2 file to the connection. The file is sent as
// the raw request body, or as the "file" field of a multipart form.
func (h *ConnectionHandler) ImportEdi(c *fiber.Ctx) error {
	name, data, err := uploadedFile(c)
	if err != nil {
		return err
	}

	if len(bytes.TrimSpace(data)) == 0 {
		return domain.Invalid("empty EDI file")
	}

	result, err := h.Command.ImportEdi(c.UserContext(), c.Params("id"), name, bytes.NewReader(data))
	if err != nil {
		return failConnection(c, err, http.StatusInternalServerError, result)
	}

	return c.JSON(result)
}

func uploadedFile(c *fiber.Ctx) (string, []byte, error) {
	header, err := c.FormFile("file")
	if err != nil {
		return "upload", c.Body(), nil
	}

	file, err := header.Open()
	if err != nil {
		return "", nil, domain.Invalid("failed opening uploaded file: " + err.Error())
	}
	defer file.Close()

	data, err := io.ReadAll(file)
	if err != nil {
		return "", nil, domain.Invalid("failed reading uploaded file: " + err.Error())
	}

	return header.Filename, data, nil
}

// failConnection also answers what was done before the failure, if anything.
func failConnection[T any](c *fiber.Ctx, err error, fallback int, result *T) error {
	status, message := failure(c, err, fallback)
	body := fiber.Map{"error": message, "connection_id": c.Params("id")}

	if result != nil {
		body["result"] = result
	}

	return c.Status(status).JSON(body)
}
