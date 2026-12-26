package domain

// Kind says what is wrong with a request, whoever is asking.
type Kind int

// The kinds of refusal.
const (
	KindInvalid Kind = iota + 1
	KindUnauthorized
	KindNotFound
	KindConflict
	KindUnprocessable
)

// Error is a refusal the caller can read. What is not one is a failure, which is logged and never answered.
type Error struct {
	Kind    Kind
	Message string
}

func (e *Error) Error() string { return e.Message }

// Invalid refuses what the caller sent, with the reason.
func Invalid(message string) error { return &Error{Kind: KindInvalid, Message: message} }

var (
	// ErrInstallmentNotFound is returned by repositories when no receivable installment matches the lookup.
	ErrInstallmentNotFound = &Error{KindNotFound, "repository: receivable installment not found"}
	// ErrAccountNotFound is returned by repositories when the receivables account does not exist.
	ErrAccountNotFound = &Error{KindNotFound, "repository: receivables account not found"}
	// ErrConnectionNotFound is returned by repositories when the acquirer connection does not exist.
	ErrConnectionNotFound = &Error{KindNotFound, "repository: acquirer connection not found"}
	// ErrInstallmentAmbiguous is returned when a lookup without connection matches the installments
	// of more than one acquirer connection.
	ErrInstallmentAmbiguous = &Error{KindConflict, "repository: more than one connection has this receivable installment"}
)
