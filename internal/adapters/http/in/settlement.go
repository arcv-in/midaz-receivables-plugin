package in

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/services/command"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/services/query"
	"github.com/gofiber/fiber/v2"
)

// SettlementHandler answers what the external reconciler needs from this plugin:
// the expected installments (to compare against bank deposits) and the settlement
// posting once a deposit has been paired with receivables.
type SettlementHandler struct {
	Command *command.UseCase
	Query   *query.UseCase
}

// GetInstallments returns installments across all receivables accounts.
// Query params: accountId, connectionId, status, acquirer, from, to (YYYY-MM-DD), limit, offset.
func (h *SettlementHandler) GetInstallments(c *fiber.Ctx) error {
	filter, err := installmentFilter(c)
	if err != nil {
		return err
	}

	installments, err := h.Query.GetCalendar(c.UserContext(), filter)
	if err != nil {
		return err
	}

	type view struct {
		domain.Installment
		ReceivableCode string `json:"receivableCode"`
	}

	items := make([]view, len(installments))
	for i := range installments {
		items[i] = view{Installment: installments[i], ReceivableCode: installments[i].DeterministicReceivableCode()}
	}

	return c.JSON(fiber.Map{"items": items, "count": len(items)})
}

func installmentFilter(c *fiber.Ctx) (filter domain.CalendarFilter, err error) {
	filter.CompanyID, filter.Acquirer = callerCompany(c), queryAcquirer(c)

	if filter.ReceivablesAccountID, err = queryUUID(c, "accountId"); err != nil {
		return filter, err
	}

	if filter.ConnectionID, err = queryUUID(c, "connectionId"); err != nil {
		return filter, err
	}

	if filter.Status, err = queryInstallmentStatus(c); err != nil {
		return filter, err
	}

	if filter.StartDate, filter.EndDate, err = queryDays(c, "from", "to"); err != nil {
		return filter, err
	}

	filter.Limit, _ = strconv.Atoi(c.Query("limit"))
	filter.Offset, _ = strconv.Atoi(c.Query("offset"))

	return filter, nil
}

// SettleDeposit posts a bank deposit in Midaz with the matched receivables as its source.
func (h *SettlementHandler) SettleDeposit(c *fiber.Ctx) error {
	var input command.SettleDepositInput
	if err := decode(c, &input); err != nil {
		return err
	}

	if strings.TrimSpace(input.BankTransactionID) == "" {
		return domain.Invalid("bankTransactionId is required")
	}

	if len(input.Items) == 0 {
		return domain.Invalid("items must contain at least one receivable")
	}

	// 409: decide again, repeating cannot work. 502: temporary failure, repeat the same request.
	result, err := h.Command.SettleDeposit(c.UserContext(), input)
	if err != nil {
		status := http.StatusBadGateway
		if errors.Is(err, command.ErrSettlementConflict) {
			status = http.StatusConflict
		}

		return c.Status(status).JSON(fiber.Map{"error": err.Error(), "settlement": result})
	}

	return c.JSON(fiber.Map{
		"status":            "settled",
		"bankTransactionId": input.BankTransactionID,
		"reconciliationId":  input.ReconciliationID,
		"receivablesCount":  len(input.Items),
		"settlement":        result,
	})
}
