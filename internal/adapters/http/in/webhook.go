package in

import (
	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/services/command"
	"github.com/gofiber/fiber/v2"
)

// WebhookHandler answers the acquirers.
type WebhookHandler struct{ Command *command.UseCase }

// Receive processes the events of one acquirer.
func (h *WebhookHandler) Receive(acquirer domain.AcquirerType) fiber.Handler {
	return func(c *fiber.Ctx) error {
		if !isUUID(c.Params("connection_id")) {
			return command.ErrWebhookConnectionNotFound
		}

		headers := make(map[string]string)
		c.Request().Header.VisitAll(func(key, value []byte) { headers[string(key)] = string(value) })

		result, err := h.Command.ReceiveWebhook(c.UserContext(), command.ReceiveWebhookInput{
			Acquirer: acquirer, ConnectionID: c.Params("connection_id"), Headers: headers, Body: c.Body(),
		})
		if err != nil {
			return err
		}

		return c.JSON(result)
	}
}
