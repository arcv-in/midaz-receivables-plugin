package command

import (
	"context"
	"errors"
	"fmt"
	"strings"

	libCommons "github.com/LerianStudio/lib-commons/v2/commons"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
)

var (
	// ErrReverseInvalidKind is returned when the reversal is neither a cancellation nor a chargeback.
	ErrReverseInvalidKind = &domain.Error{Kind: domain.KindInvalid, Message: "reverse_acquirer_sale: kind must be CANCELLATION or CHARGEBACK"}
	// ErrReverseMissingSale is returned when the request does not say which sale it is about.
	ErrReverseMissingSale = &domain.Error{Kind: domain.KindInvalid, Message: "reverse_acquirer_sale: connection_id and nsu are required"}
	// ErrReverseSaleNotFound is returned when the sale was never booked.
	ErrReverseSaleNotFound = &domain.Error{Kind: domain.KindNotFound,
		Message: "reverse_acquirer_sale: sale has no installments for this connection and nsu"}
	// ErrReverseUnknownInstallment is returned when the sale does not have one of the installments asked for.
	ErrReverseUnknownInstallment = &domain.Error{Kind: domain.KindInvalid,
		Message: "reverse_acquirer_sale: requested installment does not exist on this sale"}
)

// Reversal actions reported per installment.
const (
	ReversalActionMidazCancelled = "MIDAZ_PENDING_CANCELLED" // pending D+0 booking cancelled and its funding undone in Midaz
	ReversalActionDebtRecorded   = "ACQUIRER_DEBT_RECORDED"  // already settled: amount owed recorded locally, nothing posted to Midaz
	ReversalActionAlreadyDone    = "ALREADY_REVERSED"        // installment was already cancelled / charged back
)

// ReverseSaleInput describes a cancellation or chargeback reported for a sale.
type ReverseSaleInput struct {
	ConnectionID string
	NSU          string
	Kind         domain.ReversalKind
	Reason       string
	// InstallmentNumbers limits the reversal to these installments; empty means the whole sale.
	InstallmentNumbers []int
	// FeeReturned is what the merchant saw in the acquirer. nil follows the rule of the connection.
	FeeReturned *bool
}

// InstallmentReversalResult reports what happened to one installment.
type InstallmentReversalResult struct {
	InstallmentID     string                   `json:"installmentId"`
	InstallmentNumber int                      `json:"installmentNumber"`
	PreviousStatus    domain.InstallmentStatus `json:"previousStatus"`
	Status            domain.InstallmentStatus `json:"status"`
	Action            string                   `json:"action"`
}

// ReverseSale undoes the D+0 receivable booking of a cancelled or charged-back sale. When it stops halfway, it returns what was
// already done.
//
// Before settlement the pending REC-* transaction is cancelled in Midaz (POST /transactions/{id}/cancel) and
// the FUND-* transaction that fed @acquirer_<name> is reverted (POST /transactions/{id}/revert), so both the
// receivables account and the acquirer liquidity account return to where they were before the sale.
//
// The fee comes back or is lost according to the rule of the connection (domain.ReversalRule).
//
// After settlement the money has already moved to the merchant's bank account, so nothing is posted to Midaz at
// that moment: the installment is flagged and the amount owed to the acquirer is recorded; the ledger only changes
// when the acquirer nets it in a future settlement (CHARGEBACK deduction in SettleDeposit).
func (uc *UseCase) ReverseSale(ctx context.Context, input ReverseSaleInput) ([]InstallmentReversalResult, error) {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "command.reverse_sale")
	defer span.End()

	if !input.Kind.Valid() {
		return nil, ErrReverseInvalidKind
	}

	if strings.TrimSpace(input.ConnectionID) == "" || strings.TrimSpace(input.NSU) == "" {
		return nil, ErrReverseMissingSale
	}

	installments, err := uc.InstallmentRepo.FindBySale(ctx, input.ConnectionID, input.NSU)
	if err != nil {
		return nil, fmt.Errorf("reverse_acquirer_sale: failed listing installments: %w", err)
	}

	if len(installments) == 0 {
		return nil, ErrReverseSaleNotFound
	}

	selected, err := selectInstallments(installments, input.InstallmentNumbers)
	if err != nil {
		return nil, err
	}

	feeReturned := func(bool) bool { return *input.FeeReturned }

	if input.FeeReturned == nil && anyInForce(selected) {
		conn, err := uc.ConnectionRepo.Find(ctx, input.ConnectionID)
		if err != nil {
			return []InstallmentReversalResult{}, fmt.Errorf("reverse_acquirer_sale: connection lookup failed: %w", err)
		}

		feeReturned = func(deposited bool) bool { return conn.ReversalRule.ReturnsFee(input.Kind, deposited) }
	}

	results := make([]InstallmentReversalResult, 0, len(selected))

	for _, inst := range selected {
		result, err := uc.reverseInstallment(ctx, input, inst, feeReturned)
		if err != nil {
			return results, err
		}

		results = append(results, result)
	}

	return results, nil
}

func (uc *UseCase) reverseInstallment(ctx context.Context, input ReverseSaleInput, inst domain.Installment, feeReturned func(deposited bool) bool) (InstallmentReversalResult, error) {
	result := InstallmentReversalResult{
		InstallmentID:     inst.ID,
		InstallmentNumber: inst.InstallmentNumber,
		PreviousStatus:    inst.Status,
		Status:            inst.Status,
		Action:            ReversalActionAlreadyDone,
	}

	if undone(inst) {
		return result, nil
	}

	reversal := domain.InstallmentReversal{Status: input.Kind.TargetStatus(), Reason: strings.TrimSpace(input.Reason), ReversedAt: uc.Now()}
	if reversal.Reason == "" {
		reversal.Reason = string(input.Kind)
	}

	reversal.LostFee, reversal.AcquirerDebitAmount = inst.ReversalCost(feeReturned(inst.Deposited()))

	result.Action = ReversalActionDebtRecorded

	if !inst.Deposited() {
		if err := uc.undoBooking(ctx, input.Kind, inst); err != nil {
			return result, err
		}

		result.Action = ReversalActionMidazCancelled
	}

	if err := uc.InstallmentRepo.MarkReversed(ctx, inst.ID, reversal); err != nil {
		return result, fmt.Errorf("reverse_acquirer_sale: failed recording reversal of installment %d: %w", inst.InstallmentNumber, err)
	}

	result.Status = reversal.Status

	return result, nil
}

// undoBooking removes the D+0 booking of an unsettled installment from Midaz. Every step is
// idempotent, so a failed call can simply be retried.
func (uc *UseCase) undoBooking(ctx context.Context, kind domain.ReversalKind, inst domain.Installment) error {
	// REC-*: @acquirer_<name> -> receivables + mdr (pending). Cancel releases the hold back to @acquirer.
	if hasTxID(inst.MidazReceivableTxID) {
		if err := uc.cancelOrRevert(ctx, *inst.MidazReceivableTxID); err != nil {
			return fmt.Errorf("reverse_acquirer_sale: failed undoing receivable booking of installment %d: %w", inst.InstallmentNumber, err)
		}
	}

	// FUND-*: @external/BRL -> @acquirer_<name> (committed). Revert it so the acquirer account goes back to zero.
	if hasTxID(inst.MidazFundingTxID) {
		_, err := uc.MidazRepo.RevertTransaction(ctx, uc.Options.OrganizationID, uc.Options.LedgerID, *inst.MidazFundingTxID)
		if err != nil && !errors.Is(err, domain.ErrMidazTransactionAlreadyReverted) {
			return fmt.Errorf("reverse_acquirer_sale: failed reverting funding of installment %d: %w", inst.InstallmentNumber, err)
		}

		return nil
	}

	// Installments booked before the funding transaction ID was stored: post the mirrored entry instead.
	if _, err := uc.MidazRepo.PostTransaction(ctx, uc.Options.OrganizationID, uc.Options.LedgerID, &domain.MidazTransactionPayload{
		ChartOfAccountsGroupName: "ACQUIRER_FUNDING",
		Description: fmt.Sprintf("Reversal of %s Acquirer Liquidity for Sale NSU %s (Installment %d)",
			inst.Acquirer, inst.NSU, inst.InstallmentNumber),
		Code:                    inst.DeterministicCode("UNFUND"),
		Amount:                  inst.GrossAmount,
		SourceAccountAlias:      domain.AcquirerInternalAccountAlias(inst.Acquirer),
		DestinationAccountAlias: domain.ExternalBRLAccountAlias,
		Metadata: map[string]any{
			"origin":             "acquirer",
			"acquirer":           string(inst.Acquirer),
			"nsu":                inst.NSU,
			"installment_number": inst.InstallmentNumber,
			"reversal_kind":      string(kind),
		},
	}); err != nil {
		return fmt.Errorf("reverse_acquirer_sale: failed posting funding reversal of installment %d: %w", inst.InstallmentNumber, err)
	}

	return nil
}

// cancelOrRevert cancels a pending transaction. If Midaz says it is no longer pending, the settlement flow
// may already have committed it, so it is reverted instead. Both refusing means it was already cancelled.
func (uc *UseCase) cancelOrRevert(ctx context.Context, txID string) error {
	err := uc.MidazRepo.CancelTransaction(ctx, uc.Options.OrganizationID, uc.Options.LedgerID, txID)
	if !errors.Is(err, domain.ErrMidazTransactionNotPending) {
		return err
	}

	_, err = uc.MidazRepo.RevertTransaction(ctx, uc.Options.OrganizationID, uc.Options.LedgerID, txID)
	if errors.Is(err, domain.ErrMidazTransactionAlreadyReverted) || errors.Is(err, domain.ErrMidazTransactionNotPending) {
		return nil
	}

	return err
}

func undone(inst domain.Installment) bool {
	return inst.Status == domain.InstallmentStatusCancelled || inst.Status == domain.InstallmentStatusChargeback
}

func anyInForce(installments []domain.Installment) bool {
	for _, inst := range installments {
		if !undone(inst) {
			return true
		}
	}

	return false
}

// selectInstallments picks each number once, in the order asked for.
func selectInstallments(all []domain.Installment, numbers []int) ([]domain.Installment, error) {
	if len(numbers) == 0 {
		return all, nil
	}

	byNumber := make(map[int]domain.Installment, len(all))
	for _, inst := range all {
		byNumber[inst.InstallmentNumber] = inst
	}

	selected := make([]domain.Installment, 0, len(numbers))
	seen := make(map[int]bool, len(numbers))

	for _, n := range numbers {
		if seen[n] {
			continue
		}

		inst, ok := byNumber[n]
		if !ok {
			return nil, fmt.Errorf("%w: %d", ErrReverseUnknownInstallment, n)
		}

		seen[n] = true
		selected = append(selected, inst)
	}

	return selected, nil
}
