package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	libCommons "github.com/LerianStudio/lib-commons/v2/commons"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
	"github.com/shopspring/decimal"
)

const (
	// FeeTypeMDRAdjustment is a deduction for sales fees above the ones booked from the agreed rates. It
	// belongs with the other sales fees, in the MDR account.
	FeeTypeMDRAdjustment = "MDR_ADJUSTMENT"
	// FeeTypeLoanRepayment is what the acquirer kept to pay back a loan it gave. It is not a fee: the money
	// leaves the ledger the same way the loan came in, through the external account.
	FeeTypeLoanRepayment = "LOAN_REPAYMENT"
)

var (
	// ErrNoSettlementItems is returned when the deposit pays nothing.
	ErrNoSettlementItems = &domain.Error{Kind: domain.KindInvalid, Message: "settle_matched_receivable: no matched items provided"}
	// ErrSettlementConflict signals that nothing was posted because the request no longer fits the
	// installments' state: one of them was cancelled, charged back or settled by another decision, does
	// not exist, or the amounts do not add up. Retrying the same request cannot succeed; the reconciler
	// must decide again.
	ErrSettlementConflict = &domain.Error{Kind: domain.KindConflict, Message: "settle_matched_receivable: settlement conflicts with the current receivables"}
	// ErrSettlementFollowUpFailed signals that the settlement was posted to Midaz but at least one
	// follow-up step (marking installments as reconciled or notifying Open Finance) failed.
	// Callers can use errors.Is to tell it apart from a settlement that was not posted at all.
	ErrSettlementFollowUpFailed = errors.New("settle_matched_receivable: settlement posted to Midaz but follow-up steps failed")
)

// SettlementItem identifies one expected installment that the external reconciler
// paired with the bank deposit.
type SettlementItem struct {
	ReceivableCode string          `json:"receivableCode"` // Deterministic code, e.g. "REC-SUMUP-987654321-1"
	Amount         decimal.Decimal `json:"amount"`         // e.g. 97.00 (defaults to the installment net amount)
}

// SettlementDeduction is what the acquirer kept from the deposit.
type SettlementDeduction struct {
	FeeType     string          `json:"feeType"`     // e.g. "MACHINE_RENTAL", "CHARGEBACK", "ANTICIPATION_FEE"
	ChargedBy   string          `json:"chargedBy"`   // e.g. "SUMUP", "PAGBANK"
	Description string          `json:"description"` // e.g. "Monthly POS Terminal Rental"
	Amount      decimal.Decimal `json:"amount"`
	// ReceivableCode is the installment undone that the acquirer is taking back, in a CHARGEBACK.
	ReceivableCode string `json:"receivableCode,omitempty"`
}

// SettleDepositInput is sent by the external reconciler once it has decided that a
// bank deposit corresponds to one or more receivables. The Open Finance plugin posted the deposit from
// the external account when it arrived, so here the receivables go to the external account: what was
// owed has been paid, and the bank account is not touched again.
type SettleDepositInput struct {
	OrganizationID     string                `json:"organizationId"`     // empty is the one of the service
	LedgerID           string                `json:"ledgerId"`           // empty is the one of the service
	ReconciliationID   string                `json:"reconciliationId"`   // Reference of the reconciler's decision
	BankTransactionID  string                `json:"bankTransactionId"`  // e.g. "OFP-SICREDI-998877"
	TotalDepositAmount decimal.Decimal       `json:"totalDepositAmount"` // Net amount deposited in bank
	SettlementDate     time.Time             `json:"settlementDate"`
	Items              []SettlementItem      `json:"items"`
	Deductions         []SettlementDeduction `json:"deductions,omitempty"` // Tariffs/deductions deducted by acquirer
	// Surplus is what the deposit has above the receivables, such as cents of rounding. It belongs to
	// no installment, so nothing is written off for it.
	Surplus decimal.Decimal `json:"surplus"`
	// FeeExcess is how much the fees booked from the agreed rates were above what the acquirer kept. It
	// leaves the MDR account, because it came in the deposit.
	FeeExcess decimal.Decimal `json:"feeExcess"`
}

// SettlementResult describes a settlement that exists in Midaz.
type SettlementResult struct {
	MidazTransactionID string `json:"midazTransactionId,omitempty"`
	AlreadySettled     bool   `json:"alreadySettled"` // posted by an earlier call with the same reconciliationId
}

// settlement is what a deposit pays, already checked against the installments.
type settlement struct {
	installments []*domain.Installment // still to be settled
	sources      []domain.TransactionSourceLeg
	account      *domain.ReceivablesAccount
	debits       []*domain.Installment // undone, that the acquirer takes back in this deposit

	alreadyPosted bool
	postedTxID    string
}

// SettleDeposit writes off in Midaz the receivables a bank deposit paid.
//
// It is safe to repeat with the same input: every item is validated before anything is posted, and
// when a previous call already posted the settlement (some items carry this reconciliationId) only
// the missing follow-up steps run. It never posts the remaining items as a second settlement.
func (uc *UseCase) SettleDeposit(ctx context.Context, input SettleDepositInput) (*SettlementResult, error) {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "command.settle_deposit")
	defer span.End()

	if len(input.Items) == 0 {
		return nil, ErrNoSettlementItems
	}

	if input.Surplus.IsNegative() || input.FeeExcess.IsNegative() {
		return nil, fmt.Errorf("%w: the surplus and the fee excess cannot be negative", ErrSettlementConflict)
	}

	if input.OrganizationID == "" {
		input.OrganizationID = uc.Options.OrganizationID
	}

	if input.LedgerID == "" {
		input.LedgerID = uc.Options.LedgerID
	}

	if input.SettlementDate.IsZero() {
		input.SettlementDate = uc.Now()
	}

	paid, err := uc.resolveSettlement(ctx, input)
	if err != nil {
		return nil, err
	}

	// The settlement is already in Midaz: finish whatever a previous call left undone.
	if paid.alreadyPosted {
		return uc.finishSettlement(ctx, input, &SettlementResult{MidazTransactionID: paid.postedTxID, AlreadySettled: true}, paid)
	}

	payload, err := settlementPayload(input, paid)
	if err != nil {
		return nil, err
	}

	// Committing releases what was on hold in @acquirer_<name> to the receivables account.
	for _, inst := range paid.installments {
		if !hasTxID(inst.MidazReceivableTxID) {
			continue
		}

		if err := uc.MidazRepo.CommitTransaction(ctx, input.OrganizationID, input.LedgerID, *inst.MidazReceivableTxID); err != nil {
			return nil, fmt.Errorf("settle_matched_receivable: failed committing pending receivable %s: %w", inst.DeterministicReceivableCode(), err)
		}
	}

	txID, err := uc.MidazRepo.PostMultiSourceTransaction(ctx, input.OrganizationID, input.LedgerID, payload)
	if err != nil {
		return nil, fmt.Errorf("settle_matched_receivable: failed posting multi-source settlement to Midaz: %w", err)
	}

	return uc.finishSettlement(ctx, input, &SettlementResult{MidazTransactionID: txID}, paid)
}

// resolveSettlement finds every installment of the request and refuses the ones that can not be paid by it.
func (uc *UseCase) resolveSettlement(ctx context.Context, input SettleDepositInput) (*settlement, error) {
	paid := &settlement{}

	for _, item := range input.Items {
		inst, err := uc.installmentByCode(ctx, item.ReceivableCode)
		if err != nil {
			return nil, err
		}

		if inst.Status == domain.InstallmentStatusReconciled {
			settledBy := ""
			if inst.ReconciliationID != nil {
				settledBy = *inst.ReconciliationID
			}

			if settledBy != input.ReconciliationID {
				return nil, fmt.Errorf("%w: installment %s was already settled by reconciliation %q", ErrSettlementConflict, item.ReceivableCode, settledBy)
			}

			if inst.MidazSettlementTxID != nil {
				paid.postedTxID = *inst.MidazSettlementTxID
			}

			paid.alreadyPosted = true

			continue
		}

		// A cancelled / charged-back installment no longer has a pending booking to commit, so it cannot be
		// the source of a deposit. Fail loudly so the match is reviewed instead of posting a wrong entry.
		if undone(*inst) {
			return nil, fmt.Errorf("%w: installment %s is %s and cannot be settled", ErrSettlementConflict, item.ReceivableCode, inst.Status)
		}

		account, err := uc.AccountRepo.Find(ctx, inst.ReceivablesAccountID)
		if err != nil {
			return nil, fmt.Errorf("settle_matched_receivable: account lookup failed: %w", err)
		}

		if paid.account != nil && paid.account.CompanyID != account.CompanyID {
			return nil, fmt.Errorf("%w: the receivables belong to different companies", ErrSettlementConflict)
		}

		paid.account = account
		paid.installments = append(paid.installments, inst)
		paid.sources = append(paid.sources, receivableLeg(item, inst, account))
	}

	debits, err := uc.findDebits(ctx, input)
	if err != nil {
		return nil, err
	}

	paid.debits = debits

	return paid, nil
}

// findDebits returns the installments undone that the acquirer takes back in this deposit. Each one is taken once
// and for what it still owes: a merchant may have corrected the amount after the reconciler read it.
func (uc *UseCase) findDebits(ctx context.Context, input SettleDepositInput) ([]*domain.Installment, error) {
	var debits []*domain.Installment

	for _, deduction := range input.Deductions {
		if deduction.ReceivableCode == "" {
			continue
		}

		inst, err := uc.installmentByCode(ctx, deduction.ReceivableCode)
		if err != nil {
			return nil, err
		}

		if inst.AcquirerDebitAmount == nil || !inst.AcquirerDebitAmount.Round(2).Equal(deduction.Amount) {
			return nil, fmt.Errorf("%w: installment %s does not owe %s", ErrSettlementConflict, deduction.ReceivableCode, deduction.Amount.StringFixed(2))
		}

		if inst.DebitReconciliationID != nil && *inst.DebitReconciliationID != input.ReconciliationID {
			return nil, fmt.Errorf("%w: installment %s was already taken back by reconciliation %q", ErrSettlementConflict,
				deduction.ReceivableCode, *inst.DebitReconciliationID)
		}

		debits = append(debits, inst)
	}

	return debits, nil
}

func (uc *UseCase) installmentByCode(ctx context.Context, code string) (*domain.Installment, error) {
	ref, err := domain.ParseDeterministicReceivableCode(code)
	if err != nil {
		return nil, fmt.Errorf("%w: failed parsing receivable code %s: %w", ErrSettlementConflict, code, err)
	}

	inst, err := uc.InstallmentRepo.Find(ctx, ref)
	if errors.Is(err, domain.ErrInstallmentNotFound) || errors.Is(err, domain.ErrInstallmentAmbiguous) {
		return nil, fmt.Errorf("%w: %s: %w", ErrSettlementConflict, code, err)
	}

	if err != nil {
		return nil, fmt.Errorf("settle_matched_receivable: database query failed: %w", err)
	}

	return inst, nil
}

func receivableLeg(item SettlementItem, inst *domain.Installment, account *domain.ReceivablesAccount) domain.TransactionSourceLeg {
	amount := item.Amount
	if amount.IsZero() {
		amount = inst.NetAmount
	}

	return domain.TransactionSourceLeg{
		AccountAlias: account.AccountAlias,
		Amount:       amount,
		Description:  fmt.Sprintf("Receivable %s (NSU: %s)", item.ReceivableCode, inst.NSU),
		Metadata: map[string]any{
			"receivable_code":    item.ReceivableCode,
			"nsu":                inst.NSU,
			"installment_number": inst.InstallmentNumber,
			"acquirer":           string(inst.Acquirer),
			"receivable_id":      inst.ID,
		},
	}
}

// settlementPayload is one transaction from the receivables to the external account and to where each deduction belongs. It
// refuses amounts that do not add up to the deposit.
func settlementPayload(input SettleDepositInput, paid *settlement) (*domain.MultiSourceTransactionPayload, error) {
	sources := paid.sources

	if input.FeeExcess.IsPositive() {
		// Midaz refuses an account on both sides of a transaction, and the two cancel each other out.
		for _, deduction := range input.Deductions {
			if deduction.FeeType == FeeTypeMDRAdjustment {
				return nil, fmt.Errorf("%w: the fees cannot be both above and below the agreed rates", ErrSettlementConflict)
			}
		}

		sources = append(sources, domain.TransactionSourceLeg{
			AccountAlias: mdrAlias(paid.account),
			Amount:       input.FeeExcess,
			Description:  "Fees below the agreed rates",
			Metadata:     map[string]any{"reason": FeeTypeMDRAdjustment, "bank_tx_id": input.BankTransactionID},
		})
	}

	total := decimal.Zero
	for _, leg := range sources {
		total = total.Add(leg.Amount)
	}

	legs, deducted := deductionLegs(input, paid.account)

	writtenOff := total.Sub(deducted)
	if !writtenOff.IsPositive() {
		return nil, fmt.Errorf("%w: the deductions %s take all of the receivables %s", ErrSettlementConflict, deducted.StringFixed(2), total.StringFixed(2))
	}

	if !input.TotalDepositAmount.IsZero() && !writtenOff.Add(input.Surplus).Equal(input.TotalDepositAmount) {
		return nil, fmt.Errorf("%w: receivables and fee excess %s minus deductions %s plus surplus %s do not equal the deposit %s", ErrSettlementConflict,
			total.StringFixed(2), deducted.StringFixed(2), input.Surplus.StringFixed(2), input.TotalDepositAmount.StringFixed(2))
	}

	return &domain.MultiSourceTransactionPayload{
		ChartOfAccountsGroupName: "OPEN_FINANCE_SYNC",
		Description:              fmt.Sprintf("%d receivables paid by deposit %s", len(paid.installments), input.BankTransactionID),
		Code:                     input.BankTransactionID,
		TotalAmount:              total,
		AssetCode:                "BRL",
		Sources:                  sources,
		DestinationAccountAlias:  domain.ExternalBRLAccountAlias,
		Deductions:               legs,
		Metadata: map[string]any{
			"reconciliation_id":       input.ReconciliationID,
			"bank_tx_id":              input.BankTransactionID,
			"receivables_count":       len(paid.installments),
			"deductions_count":        len(legs),
			"settlement_date":         input.SettlementDate.Format("2006-01-02"),
			"reconciliation_strategy": "MULTI_SOURCE_SETTLEMENT",
		},
	}, nil
}

func deductionLegs(input SettleDepositInput, account *domain.ReceivablesAccount) ([]domain.TransactionDestinationLeg, decimal.Decimal) {
	feeAlias := account.FeeAccountAlias
	if feeAlias == "" {
		feeAlias = domain.FeeAccountAlias(account.AccountAlias)
	}

	var legs []domain.TransactionDestinationLeg

	total := decimal.Zero

	for _, deduction := range input.Deductions {
		if !deduction.Amount.IsPositive() {
			continue
		}

		alias := feeAlias

		switch deduction.FeeType {
		case FeeTypeMDRAdjustment:
			alias = mdrAlias(account)
		case FeeTypeLoanRepayment:
			alias = domain.ExternalBRLAccountAlias
		}

		total = total.Add(deduction.Amount)
		legs = append(legs, domain.TransactionDestinationLeg{
			AccountAlias: alias,
			Amount:       deduction.Amount,
			Description:  fmt.Sprintf("%s Deduction: %s", deduction.ChargedBy, deduction.Description),
			Metadata: map[string]any{
				"fee_type":   deduction.FeeType,
				"charged_by": deduction.ChargedBy,
				"reason":     deduction.Description,
				"bank_tx_id": input.BankTransactionID,
			},
		})
	}

	return legs, total
}

// finishSettlement runs the steps that follow the Midaz posting: marking installments as reconciled
// and telling Open Finance which transaction wrote off the sales of the deposit. The settlement is
// already posted, so every step is attempted and the failures are collected.
func (uc *UseCase) finishSettlement(ctx context.Context, input SettleDepositInput, result *SettlementResult, paid *settlement) (*SettlementResult, error) {
	txID := result.MidazTransactionID

	var failures []error

	for _, inst := range paid.installments {
		if err := uc.InstallmentRepo.MarkReconciled(ctx, inst.ID, txID, input.ReconciliationID, input.SettlementDate); err != nil {
			failures = append(failures, fmt.Errorf("mark installment %s as reconciled (settlement tx %s): %w", inst.ID, txID, err))
		}
	}

	for _, inst := range paid.debits {
		if err := uc.InstallmentRepo.MarkDebitTaken(ctx, inst.ID, input.ReconciliationID, input.SettlementDate); err != nil {
			failures = append(failures, fmt.Errorf("mark debit of installment %s as taken (settlement tx %s): %w", inst.ID, txID, err))
		}
	}

	if input.BankTransactionID != "" {
		if err := uc.OpenFinanceRepo.MarkTransactionProcessed(ctx, input.BankTransactionID, txID); err != nil {
			failures = append(failures, fmt.Errorf("notify open finance that bank transaction %s was processed (settlement tx %s): %w", input.BankTransactionID, txID, err))
		}
	}

	if len(failures) > 0 {
		return result, errors.Join(append([]error{ErrSettlementFollowUpFailed}, failures...)...)
	}

	return result, nil
}
