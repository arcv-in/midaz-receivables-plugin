package domain

import "time"

// CalendarFilter specifies query options for retrieving installment schedules.
type CalendarFilter struct {
	CompanyID            string // Optional: only accounts of this company
	ReceivablesAccountID string // Optional: empty lists installments across all receivables accounts
	ConnectionID         string // Optional
	Acquirer             *AcquirerType
	Status               *InstallmentStatus
	StartDate            *time.Time
	EndDate              *time.Time
	Limit                int
	Offset               int
}
