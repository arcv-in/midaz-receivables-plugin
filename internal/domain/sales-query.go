package domain

import (
	"time"

	"github.com/shopspring/decimal"
)

// ErrSaleNotFound is returned when the sale does not exist or belongs to another company.
var ErrSaleNotFound = &Error{KindNotFound, "sale not found"}

// SaleStatus sums up the installments of a sale.
type SaleStatus string

const (
	SaleStatusOpen       SaleStatus = "OPEN"       // something still to be paid, nothing late
	SaleStatusOverdue    SaleStatus = "OVERDUE"    // an unpaid installment is past its expected date
	SaleStatusSettled    SaleStatus = "SETTLED"    // every installment was paid and reconciled
	SaleStatusCancelled  SaleStatus = "CANCELLED"  // at least one installment was cancelled
	SaleStatusChargeback SaleStatus = "CHARGEBACK" // at least one installment was charged back
)

// Valid reports whether the status exists.
func (s SaleStatus) Valid() bool {
	switch s {
	case SaleStatusOpen, SaleStatusOverdue, SaleStatusSettled, SaleStatusCancelled, SaleStatusChargeback:
		return true
	default:
		return false
	}
}

// SaleListFilter narrows the listing of sales. Dates are days in Brazil, both included.
type SaleListFilter struct {
	CompanyID    string // Optional: only sales of this company
	ConnectionID string
	NSU          string // start of the NSU
	Statuses     []SaleStatus
	From         *time.Time
	To           *time.Time
	ReversedFrom *time.Time // day it was undone
	ReversedTo   *time.Time
	Limit        int
	Offset       int
}

// SaleView is a sale plus how much of it was paid.
type SaleView struct {
	ID                string          `json:"id"`
	ConnectionID      string          `json:"connectionId"`
	Acquirer          AcquirerType    `json:"acquirer"`
	NSU               string          `json:"nsu"`
	AuthorizationCode string          `json:"authorizationCode,omitempty"`
	SaleDate          time.Time       `json:"saleDate"`
	SaleDay           string          `json:"saleDay"` // YYYY-MM-DD in Brazil
	GrossAmount       decimal.Decimal `json:"grossAmount"`
	FeeAmount         decimal.Decimal `json:"feeAmount"`
	FeeEstimated      bool            `json:"feeEstimated,omitempty"` // from the agreed rates: the acquirer did not send it
	NetAmount         decimal.Decimal `json:"netAmount"`
	InstallmentsCount int             `json:"installmentsCount"`
	PaymentMethod     string          `json:"paymentMethod"`
	CardBrand         string          `json:"cardBrand,omitempty"`
	Status            SaleStatus      `json:"status"`
	SettledCount      int             `json:"settledCount"`       // installments already paid
	NextDate          *time.Time      `json:"nextDate,omitempty"` // expected date of the oldest unpaid installment
	Customer          *Customer       `json:"customer,omitempty"`
	PayerName         string          `json:"payerName,omitempty"` // on the card or Pix account: may not be the customer

	// About the installments cancelled or charged back, only when there are any.
	ReversedDay    string           `json:"reversedDay,omitempty"` // YYYY-MM-DD in Brazil, of the first one
	ReversedAmount *decimal.Decimal `json:"reversedAmount,omitempty"`
	ReturnedFee    *decimal.Decimal `json:"returnedFee,omitempty"`
	LostFee        *decimal.Decimal `json:"lostFee,omitempty"`      // the rest of their fee, which the acquirer kept
	PendingDebit   *decimal.Decimal `json:"pendingDebit,omitempty"` // what the acquirer has not taken from a deposit yet
}

// SaleDetail is a sale with its installments.
type SaleDetail struct {
	SaleView
	Installments []Installment `json:"installments"`
}

// SaleChange is a sale as it is now, for a service that keeps its own copy.
type SaleChange struct {
	SaleView
	CompanyID string    `json:"companyId,omitempty"` // empty while the receivables account has no company
	UpdatedAt time.Time `json:"updatedAt"`           // last change of the sale, its installments or its account
}

// SaleChangeCursor is the position after which changes are read: those of the last sale received.
type SaleChangeCursor struct {
	Since   time.Time
	AfterID string // Optional: without it, sales changed exactly at Since are included
}

// SalesTotals covers every sale of the filter, not only the page. Reversed sales (cancelled or charged
// back, even in part) are left out of the amounts and counted apart.
type SalesTotals struct {
	Count          int             `json:"-"` // every sale, reversed ones included
	GrossAmount    decimal.Decimal `json:"grossAmount"`
	FeeAmount      decimal.Decimal `json:"feeAmount"`
	NetAmount      decimal.Decimal `json:"netAmount"`
	ReversedCount  int             `json:"reversedCount"`
	ReversedAmount decimal.Decimal `json:"reversedAmount"` // gross
}

// AgendaEntry is what one connection is expected to pay on one day.
type AgendaEntry struct {
	Date         string          `json:"date"` // YYYY-MM-DD
	ConnectionID string          `json:"connectionId"`
	Acquirer     AcquirerType    `json:"acquirer"`
	Count        int             `json:"count"` // installments
	GrossAmount  decimal.Decimal `json:"grossAmount"`
	FeeAmount    decimal.Decimal `json:"feeAmount"`
	NetAmount    decimal.Decimal `json:"netAmount"`
	Overdue      bool            `json:"overdue"`
}

// SalesSlice sums the sales of one kind made in a month through one connection. Reversed ones are only counted.
type SalesSlice struct {
	Month             string           `json:"month"` // YYYY-MM
	ConnectionID      string           `json:"connectionId"`
	Acquirer          AcquirerType     `json:"acquirer"`
	PaymentMethod     string           `json:"paymentMethod"`
	CardBrand         string           `json:"cardBrand"`
	InstallmentsCount int              `json:"installmentsCount"`
	FeeEstimated      bool             `json:"feeEstimated"` // the acquirer did not tell the fee, so it is the agreed one
	Count             int              `json:"count"`
	GrossAmount       decimal.Decimal  `json:"grossAmount"`
	FeeAmount         decimal.Decimal  `json:"feeAmount"`
	AgreedFee         *decimal.Decimal `json:"agreedFeeAmount"` // by the current rates of the connection; nil when they lack this kind
	ReversedCount     int              `json:"reversedCount"`
	ReversedAmount    decimal.Decimal  `json:"reversedAmount"` // gross
}

// SalesReportFilter narrows the report. Empty fields do not.
type SalesReportFilter struct {
	CompanyID    string
	ConnectionID string
	From, To     *time.Time // days of the sale, both included
}

// LossSlice sums the sales undone in a month for the same reason, through one connection.
type LossSlice struct {
	Month          string          `json:"month"` // YYYY-MM in which they were undone
	ConnectionID   string          `json:"connectionId"`
	Acquirer       AcquirerType    `json:"acquirer"`
	Status         SaleStatus      `json:"status"` // CANCELLED or CHARGEBACK
	Count          int             `json:"count"`
	ReversedAmount decimal.Decimal `json:"reversedAmount"` // gross
	LostFee        decimal.Decimal `json:"lostFee"`
	PendingDebit   decimal.Decimal `json:"pendingDebit"`
}
