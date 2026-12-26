package in

import (
	"errors"
	"net/http"

	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/services/command"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/services/query"
	"github.com/gofiber/fiber/v2"
)

// AccountHandler answers the routes of the receivables accounts.
type AccountHandler struct {
	Command *command.UseCase
	Query   *query.UseCase
}

// CreateAccount provisions a new receivables account in Midaz.
func (h *AccountHandler) CreateAccount(c *fiber.Ctx) error {
	var input command.CreateAccountInput
	if err := decode(c, &input); err != nil {
		return err
	}

	input.CompanyID = callerCompany(c)

	account, err := h.Command.CreateAccount(c.UserContext(), input)
	if err != nil {
		return orUnprocessable(c, err)
	}

	return c.Status(http.StatusCreated).JSON(account)
}

// GetAccounts lists the receivables accounts of the caller.
func (h *AccountHandler) GetAccounts(c *fiber.Ctx) error {
	accounts, err := h.Query.GetAccounts(c.UserContext(), callerCompany(c))
	if err != nil {
		return err
	}

	return c.JSON(accounts)
}

// GetAccount retrieves an account by its id.
func (h *AccountHandler) GetAccount(c *fiber.Ctx) error {
	account, err := h.Query.GetAccount(c.UserContext(), callerCompany(c), c.Params("id"))
	if errors.Is(err, domain.ErrAccountNotFound) {
		return fail(c, http.StatusNotFound, accountMissing)
	}

	if err != nil {
		return err
	}

	return c.JSON(account)
}

// GetCalendar retrieves the scheduled receivables of an account.
// Query params: status, acquirer, start_date, end_date (YYYY-MM-DD, ignored when they are not days), limit, offset.
func (h *AccountHandler) GetCalendar(c *fiber.Ctx) error {
	status, err := queryInstallmentStatus(c)
	if err != nil {
		return err
	}

	filter := domain.CalendarFilter{
		ReceivablesAccountID: c.Params("id"),
		Acquirer:             queryAcquirer(c),
		Status:               status,
		Limit:                c.QueryInt("limit"),
		Offset:               c.QueryInt("offset"),
	}
	filter.StartDate, _ = queryDay(c, "start_date")
	filter.EndDate, _ = queryDay(c, "end_date")

	installments, err := h.Query.GetCalendar(c.UserContext(), filter)
	if err != nil {
		return err
	}

	return c.JSON(installments)
}
