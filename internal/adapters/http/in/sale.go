package in

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/services/command"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/services/query"
	"github.com/gofiber/fiber/v2"
)

// SaleHandler answers the routes of the sales: what is to be paid by day, the sales behind it, and undoing one.
type SaleHandler struct {
	Command *command.UseCase
	Query   *query.UseCase
}

// GetAgenda returns the unpaid installments by expected day and connection. Query params: connectionId.
func (h *SaleHandler) GetAgenda(c *fiber.Ctx) error {
	connectionID, err := queryUUID(c, "connectionId")
	if err != nil {
		return err
	}

	items, err := h.Query.GetAgenda(c.UserContext(), callerCompany(c), connectionID)
	if err != nil {
		return err
	}

	return c.JSON(fiber.Map{"items": items, "count": len(items)})
}

// GetSales returns one page of sales, newest first.
// Query params: connectionId, status (one or more, comma separated), nsu, from, to, reversedFrom, reversedTo (YYYY-MM-DD), limit, offset.
func (h *SaleHandler) GetSales(c *fiber.Ctx) error {
	filter, err := saleFilter(c)
	if err != nil {
		return err
	}

	items, totals, err := h.Query.GetSales(c.UserContext(), filter)
	if err != nil {
		return err
	}

	return c.JSON(fiber.Map{"items": items, "count": len(items), "total": totals.Count, "totals": totals})
}

func saleFilter(c *fiber.Ctx) (filter domain.SaleListFilter, err error) {
	filter.CompanyID, filter.NSU = callerCompany(c), strings.TrimSpace(c.Query("nsu"))

	if filter.ConnectionID, err = queryUUID(c, "connectionId"); err != nil {
		return filter, err
	}

	if raw := strings.TrimSpace(c.Query("status")); raw != "" {
		for _, value := range strings.Split(raw, ",") {
			status := domain.SaleStatus(strings.ToUpper(strings.TrimSpace(value)))
			if !status.Valid() {
				return filter, domain.Invalid("unknown status " + value)
			}

			filter.Statuses = append(filter.Statuses, status)
		}
	}

	if filter.From, filter.To, err = queryDays(c, "from", "to"); err != nil {
		return filter, err
	}

	if filter.ReversedFrom, filter.ReversedTo, err = queryDays(c, "reversedFrom", "reversedTo"); err != nil {
		return filter, err
	}

	if filter.Limit, err = queryCount(c, "limit"); err != nil {
		return filter, err
	}

	filter.Offset, err = queryCount(c, "offset")

	return filter, err
}

func queryCount(c *fiber.Ctx, name string) (int, error) {
	raw := c.Query(name)
	if raw == "" {
		return 0, nil
	}

	count, err := strconv.ParseUint(raw, 10, 31)
	if err != nil {
		return 0, domain.Invalid(name + " must be a non-negative integer")
	}

	return int(count), nil
}

// GetSale returns a sale with its installments.
func (h *SaleHandler) GetSale(c *fiber.Ctx) error {
	if !isUUID(c.Params("id")) {
		return domain.ErrSaleNotFound
	}

	sale, err := h.Query.GetSale(c.UserContext(), callerCompany(c), c.Params("id"))
	if err != nil {
		return err
	}

	return c.JSON(sale)
}

// GetSalesReport returns the sales summed by month, connection and kind, with the fee charged and the agreed one.
// Query params: connectionId, from, to (YYYY-MM-DD).
func (h *SaleHandler) GetSalesReport(c *fiber.Ctx) error { return report(c, h.Query.GetSalesReport) }

// GetLossesReport returns the sales undone summed by month, connection and reason, with the fees lost.
// Query params: connectionId, from, to (YYYY-MM-DD, of the day they were undone).
func (h *SaleHandler) GetLossesReport(c *fiber.Ctx) error { return report(c, h.Query.GetLossesReport) }

func report[T any](c *fiber.Ctx, read func(context.Context, domain.SalesReportFilter) ([]T, error)) error {
	connectionID, err := queryUUID(c, "connectionId")
	if err != nil {
		return err
	}

	from, to, err := queryDays(c, "from", "to")
	if err != nil {
		return err
	}

	items, err := read(c.UserContext(), domain.SalesReportFilter{CompanyID: callerCompany(c), ConnectionID: connectionID, From: from, To: to})
	if err != nil {
		return err
	}

	return c.JSON(fiber.Map{"items": items})
}

// GetChanges returns the sales of every company that changed after a position, oldest change first.
// Query params: since (RFC 3339) and afterId, both from the last sale received; limit.
func (h *SaleHandler) GetChanges(c *fiber.Ctx) error {
	var cursor domain.SaleChangeCursor

	if raw := c.Query("since"); raw != "" {
		since, err := time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			return domain.Invalid("since must be an RFC 3339 time")
		}

		cursor.Since = since
	}

	afterID, err := queryUUID(c, "afterId")
	if err != nil {
		return err
	}

	cursor.AfterID = afterID

	items, err := h.Query.GetSaleChanges(c.UserContext(), cursor, c.QueryInt("limit"))
	if err != nil {
		return err
	}

	return c.JSON(fiber.Map{"items": items, "count": len(items)})
}

// ReverseSale cancels or charges back a sale by hand, for acquirers or cases that do
// not arrive by webhook (e.g. a chargeback notice read in the acquirer portal).
func (h *SaleHandler) ReverseSale(kind domain.ReversalKind) fiber.Handler {
	return func(c *fiber.Ctx) error {
		var input struct {
			Reason             string `json:"reason"`
			InstallmentNumbers []int  `json:"installmentNumbers"`
			FeeReturned        *bool  `json:"feeReturned"`
		}

		if len(c.Body()) > 0 {
			if err := c.BodyParser(&input); err != nil {
				return domain.Invalid("invalid request body")
			}
		}

		results, err := h.Command.ReverseSale(c.UserContext(), command.ReverseSaleInput{
			ConnectionID:       c.Params("id"),
			NSU:                c.Params("nsu"),
			Kind:               kind,
			Reason:             input.Reason,
			InstallmentNumbers: input.InstallmentNumbers,
			FeeReturned:        input.FeeReturned,
		})
		if err != nil && results == nil {
			return err
		}

		if err != nil { // it stopped halfway: the caller also learns what was already undone
			status, message := failure(c, err, http.StatusInternalServerError)

			return c.Status(status).JSON(fiber.Map{"error": message, "installments": results})
		}

		return c.JSON(fiber.Map{"kind": kind, "installments": results})
	}
}

// SetFeeReturned corrects what became of the fee of a sale already undone.
func (h *SaleHandler) SetFeeReturned(c *fiber.Ctx) error {
	var input struct {
		Returned *bool `json:"returned"`
	}

	if err := c.BodyParser(&input); err != nil || input.Returned == nil {
		return domain.Invalid("returned must be true or false")
	}

	if err := h.Command.SetFeeReturned(c.UserContext(), c.Params("id"), c.Params("nsu"), *input.Returned); err != nil {
		return err
	}

	return c.SendStatus(http.StatusNoContent)
}
