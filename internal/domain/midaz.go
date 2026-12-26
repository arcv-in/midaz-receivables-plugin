package domain

import (
	"errors"

	"github.com/shopspring/decimal"
)

// ErrMidazUnavailable is returned when Midaz answers 5xx: it is down or failing, and the same call may work later.
var ErrMidazUnavailable = errors.New("midaz: unavailable")

// ErrMidazIdempotencyKeyInUse is returned when Midaz answers 409 (error 0084) to a transaction
// creation. In Midaz v3 this means the X-Idempotency key is locked without a stored transaction:
// the first request is still in flight, or it failed before being persisted and the key is only
// released when its TTL expires. It is NOT proof the transaction exists.
var ErrMidazIdempotencyKeyInUse = errors.New("midaz: idempotency key already in use (request in flight or previous attempt failed)")

// MidazIdempotencyKey returns the deterministic X-Idempotency key sent with a transaction code.
// Codes are deterministic per connection/NSU/installment (FUND-, REC-, SETTLE-), so reprocessing
// the same sale always reuses the same key.
func MidazIdempotencyKey(code string) string {
	if code == "" {
		return ""
	}
	return "rec:" + code
}

// Metadata keys shared with the Open Finance plugin.
const (
	// MetadataCompanyID holds the company (Arcv gateway id) that owns a Midaz account.
	MetadataCompanyID = "arcv_company_id"
	// MetadataRole holds the role of a Midaz account, such as RoleMotherAccount.
	MetadataRole      = "arcv_role"
	RoleMotherAccount = "mother_account"
)

// MidazAccount is an account as registered in Midaz.
type MidazAccount struct {
	ID       string         `json:"id"`
	Alias    string         `json:"alias"`
	Metadata map[string]any `json:"metadata"`
}

// OwnedBy reports whether the account is marked as belonging to the company.
func (a *MidazAccount) OwnedBy(companyID string) bool {
	return a != nil && companyID != "" && a.Metadata[MetadataCompanyID] == companyID
}

// MidazTransactionPayload encapsulates the fields needed to post double-entry transactions to Midaz.
type MidazTransactionPayload struct {
	ChartOfAccountsGroupName string          `json:"chartOfAccountsGroupName"`
	Description              string          `json:"description"`
	Code                     string          `json:"code"`
	Amount                   decimal.Decimal `json:"amount"`
	AssetCode                string          `json:"assetCode"`
	SourceAccountAlias       string          `json:"sourceAccountAlias"`
	DestinationAccountAlias  string          `json:"destinationAccountAlias"`
	FeeAmount                decimal.Decimal `json:"feeAmount,omitempty"`
	FeeAccountAlias          string          `json:"feeAccountAlias,omitempty"`
	Pending                  bool            `json:"pending"`
	Metadata                 map[string]any  `json:"metadata"`
}

// TransactionSourceLeg represents an individual origin leg in an N:M multi-source transaction.
type TransactionSourceLeg struct {
	AccountAlias string          `json:"accountAlias"`
	Amount       decimal.Decimal `json:"amount"`
	Description  string          `json:"description"`
	Metadata     map[string]any  `json:"metadata,omitempty"`
}

// TransactionDestinationLeg represents an individual distribution leg (e.g. bank credit or fee deduction).
type TransactionDestinationLeg struct {
	AccountAlias string          `json:"accountAlias"`
	Amount       decimal.Decimal `json:"amount"`
	Description  string          `json:"description"`
	Metadata     map[string]any  `json:"metadata,omitempty"`
}

// MultiSourceTransactionPayload encapsulates an N:M transfer from multiple receivables sources to destinations (bank + fee subaccounts).
type MultiSourceTransactionPayload struct {
	ChartOfAccountsGroupName string                      `json:"chartOfAccountsGroupName"`
	Description              string                      `json:"description"`
	Code                     string                      `json:"code"`
	TotalAmount              decimal.Decimal             `json:"totalAmount"`
	AssetCode                string                      `json:"assetCode"`
	Sources                  []TransactionSourceLeg      `json:"sources"`
	DestinationAccountAlias  string                      `json:"destinationAccountAlias"`
	Deductions               []TransactionDestinationLeg `json:"deductions,omitempty"`
	Metadata                 map[string]any              `json:"metadata"`
}
