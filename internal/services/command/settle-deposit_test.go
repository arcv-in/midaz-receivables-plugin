package command

import (
	"context"
	"testing"
	"time"

	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

// deposit pays these receivables with a bank transaction.
func deposit(codes ...string) SettleDepositInput {
	in := SettleDepositInput{ReconciliationID: "group-1", BankTransactionID: "BANK-1"}
	for _, code := range codes {
		in.Items = append(in.Items, SettlementItem{ReceivableCode: code})
	}

	return in
}

// owed is an installment of 50 without connection in its code. It may be already settled by a reconciliation.
func owed(nsu string, status domain.InstallmentStatus, reconciliationID, settlementTx string) *domain.Installment {
	inst := &domain.Installment{ID: "inst_" + nsu, ReceivablesAccountID: "acc", Acquirer: domain.AcquirerSumUp, NSU: nsu,
		InstallmentNumber: 1, NetAmount: money("50"), Status: status, MidazReceivableTxID: ptr("rec_" + nsu)}
	if reconciliationID != "" {
		inst.ReconciliationID, inst.MidazSettlementTxID = &reconciliationID, &settlementTx
	}

	return inst
}

// owes finds the installments by their code, and their account.
func (m *mocks) owes(installments ...*domain.Installment) {
	for _, inst := range installments {
		m.installments.EXPECT().Find(whatever, ref("", inst.NSU, 1)).Return(inst, nil).AnyTimes()
	}

	m.accounts.EXPECT().Find(whatever, "acc").Return(&domain.ReceivablesAccount{ID: "acc", AccountAlias: "@rec"}, nil).AnyTimes()
}

// TestSettleDeposit tests a deposit of two receivables with a deduction. Before the transaction is posted a failure leaves nothing to
// finish; after it, the caller learns that only the bookkeeping is missing.
func TestSettleDeposit(t *testing.T) {
	day := time.Date(2026, 8, 20, 10, 0, 0, 0, time.UTC)
	first, second := owed("A", domain.InstallmentStatusPendingSettlement, "", ""), owed("B", domain.InstallmentStatusPendingSettlement, "", "")
	account := &domain.ReceivablesAccount{ID: "acc", AccountAlias: "@z_receivables", FeeAccountAlias: "@z_fees", CheckingAccountAlias: "@z_bank"}

	testSteps(t, func(_ *UseCase, m *mocks) []step {
		return []step{
			func(err error) { m.installments.EXPECT().Find(whatever, ref("", "A", 1)).Return(first, err) },
			func(err error) { m.accounts.EXPECT().Find(whatever, "acc").Return(account, err) },
			func(err error) { m.installments.EXPECT().Find(whatever, ref("", "B", 1)).Return(second, err) },
			func(err error) { m.accounts.EXPECT().Find(whatever, "acc").Return(account, err) },
			func(err error) { m.midaz.EXPECT().CommitTransaction(whatever, "org_1", "led_1", "rec_A").Return(err) },
			func(err error) { m.midaz.EXPECT().CommitTransaction(whatever, "org_1", "led_1", "rec_B").Return(err) },
			func(err error) {
				m.midaz.EXPECT().PostMultiSourceTransaction(whatever, "org_1", "led_1", gomock.Cond(func(tx *domain.MultiSourceTransactionPayload) bool {
					return tx.Code == "BANK-1" && tx.DestinationAccountAlias == domain.ExternalBRLAccountAlias && tx.TotalAmount.Equal(money("300")) &&
						len(tx.Sources) == 2 && tx.Sources[0].AccountAlias == "@z_receivables" && len(tx.Deductions) == 1 &&
						tx.Deductions[0].AccountAlias == "@z_fees" && tx.Deductions[0].Amount.Equal(money("49.90"))
				})).Return("MIDAZ-1", err)

				if err == nil {
					m.installments.EXPECT().MarkReconciled(whatever, "inst_A", "MIDAZ-1", "group-1", day)
					m.installments.EXPECT().MarkReconciled(whatever, "inst_B", "MIDAZ-1", "group-1", day)
					m.openFinance.EXPECT().MarkTransactionProcessed(whatever, "BANK-1", "MIDAZ-1")
				}
			},
		}
	}, func(uc *UseCase) error {
		in := deposit("REC-SUMUP-A-1", "REC-SUMUP-B-1")
		in.OrganizationID, in.LedgerID, in.TotalDepositAmount, in.SettlementDate = "org_1", "led_1", money("250.10"), day
		in.Items[0].Amount, in.Items[1].Amount = money("200"), money("100")
		in.Deductions = []SettlementDeduction{
			{FeeType: "MACHINE_RENTAL", ChargedBy: "SUMUP", Description: "Monthly POS terminal rental", Amount: money("49.90")},
			{FeeType: "NOTHING"},
		}

		result, err := uc.SettleDeposit(context.Background(), in)
		assert.Equal(t, err != nil, result == nil)

		return err
	})
}

// TestSettleDeposit_FollowUpFails tests that every follow-up is tried, and that the caller knows the money is already posted.
func TestSettleDeposit_FollowUpFails(t *testing.T) {
	uc, m := newUseCase(t)
	debt := owed("OLD", domain.InstallmentStatusChargeback, "", "")
	debt.AcquirerDebitAmount = ptr(money("10"))
	m.owes(owed("A", domain.InstallmentStatusPendingSettlement, "", ""), debt)
	m.midaz.EXPECT().CommitTransaction(whatever, "org", "led", "rec_A")
	m.midaz.EXPECT().PostMultiSourceTransaction(whatever, "org", "led", whatever).Return("SETTLE-TX", nil)
	m.installments.EXPECT().MarkReconciled(whatever, "inst_A", "SETTLE-TX", "group-1", fixedNow).Return(errDown)
	m.installments.EXPECT().MarkDebitTaken(whatever, "inst_OLD", "group-1", fixedNow).Return(errDown)
	m.openFinance.EXPECT().MarkTransactionProcessed(whatever, "BANK-1", "SETTLE-TX").Return(errDown)

	in := deposit("REC-SUMUP-A-1")
	in.Deductions = []SettlementDeduction{{FeeType: "CHARGEBACK", Amount: money("10"), ReceivableCode: "REC-SUMUP-OLD-1"}}

	result, err := uc.SettleDeposit(context.Background(), in)
	require.ErrorIs(t, err, ErrSettlementFollowUpFailed)
	assert.Equal(t, &SettlementResult{MidazTransactionID: "SETTLE-TX"}, result)

	for _, part := range []string{"inst_A", "inst_OLD", "notify open finance"} {
		assert.ErrorContains(t, err, part)
	}
}

// TestSettleDeposit_Resumes tests a repeated request: a previous one posted the settlement but only marked one of the installments. It
// finishes the bookkeeping, and does not post the other installment as a second deposit.
func TestSettleDeposit_Resumes(t *testing.T) {
	uc, m := newUseCase(t)
	m.owes(owed("A", domain.InstallmentStatusReconciled, "group-1", "MIDAZ-1"), owed("B", domain.InstallmentStatusPendingSettlement, "", ""))
	m.installments.EXPECT().MarkReconciled(whatever, "inst_B", "MIDAZ-1", "group-1", whatever)
	m.openFinance.EXPECT().MarkTransactionProcessed(whatever, "BANK-1", "MIDAZ-1")

	result, err := uc.SettleDeposit(context.Background(), deposit("REC-SUMUP-A-1", "REC-SUMUP-B-1"))
	require.NoError(t, err)
	assert.Equal(t, &SettlementResult{MidazTransactionID: "MIDAZ-1", AlreadySettled: true}, result)
}

// TestSettleDeposit_SettledWithoutReference tests an installment settled before the reconciliation and the transaction were recorded.
func TestSettleDeposit_SettledWithoutReference(t *testing.T) {
	uc, m := newUseCase(t)
	m.owes(owed("DONE", domain.InstallmentStatusReconciled, "", ""))
	m.openFinance.EXPECT().MarkTransactionProcessed(whatever, "BANK-1", "")

	in := deposit("REC-SUMUP-DONE-1")
	in.ReconciliationID = ""

	result, err := uc.SettleDeposit(context.Background(), in)
	require.NoError(t, err)
	assert.Equal(t, &SettlementResult{AlreadySettled: true}, result)
}

// TestSettleDeposit_Conflicts tests that the whole request is checked before Midaz is touched: a bad second item commits nothing.
func TestSettleDeposit_Conflicts(t *testing.T) {
	for name, second := range map[string]*domain.Installment{
		"settled by another reconciliation": owed("B", domain.InstallmentStatusReconciled, "group-0", "MIDAZ-0"),
		"cancelled":                         owed("B", domain.InstallmentStatusCancelled, "", ""),
		"charged back":                      owed("B", domain.InstallmentStatusChargeback, "", ""),
		"not found":                         nil,
	} {
		t.Run(name, func(t *testing.T) {
			uc, m := newUseCase(t)
			m.owes(owed("A", domain.InstallmentStatusPendingSettlement, "", ""))

			if second == nil {
				m.installments.EXPECT().Find(whatever, ref("", "B", 1)).Return(nil, domain.ErrInstallmentNotFound)
			} else {
				m.installments.EXPECT().Find(whatever, ref("", "B", 1)).Return(second, nil)
			}

			_, err := uc.SettleDeposit(context.Background(), deposit("REC-SUMUP-A-1", "REC-SUMUP-B-1"))
			require.ErrorIs(t, err, ErrSettlementConflict)
		})
	}

	uc, _ := newUseCase(t)

	_, err := uc.SettleDeposit(context.Background(), deposit("not a code"))
	require.ErrorIs(t, err, ErrSettlementConflict)

	_, err = uc.SettleDeposit(context.Background(), deposit())
	require.ErrorIs(t, err, ErrNoSettlementItems)
}

// TestSettleDeposit_TwoCompanies tests that a deposit never pays receivables of two companies.
func TestSettleDeposit_TwoCompanies(t *testing.T) {
	uc, m := newUseCase(t)

	var codes []string

	for conn, company := range map[string]string{"aaaaaaaa-0000-4000-8000-000000000003": companyA, "bbbbbbbb-0000-4000-8000-000000000003": companyB} {
		inst := &domain.Installment{ID: conn, ConnectionID: conn, ReceivablesAccountID: "acc-" + conn, Acquirer: domain.AcquirerSumUp, NSU: "1",
			InstallmentNumber: 1, Status: domain.InstallmentStatusPendingSettlement}
		m.installments.EXPECT().Find(whatever, ref(conn, "1", 1)).Return(inst, nil)
		m.accounts.EXPECT().Find(whatever, "acc-"+conn).Return(&domain.ReceivablesAccount{ID: "acc-" + conn, CompanyID: company}, nil)

		codes = append(codes, inst.DeterministicReceivableCode())
	}

	_, err := uc.SettleDeposit(context.Background(), deposit(codes...))
	require.ErrorIs(t, err, ErrSettlementConflict)
}

// TestSettleDeposit_AmountsDoNotAddUp tests that nothing is posted when the receivables are not the deposit.
func TestSettleDeposit_AmountsDoNotAddUp(t *testing.T) {
	uc, m := newUseCase(t)
	m.owes(owed("A", domain.InstallmentStatusPendingSettlement, "", ""))

	in := deposit("REC-SUMUP-A-1")
	in.TotalDepositAmount = money("49")

	_, err := uc.SettleDeposit(context.Background(), in)
	require.ErrorIs(t, err, ErrSettlementConflict)
}

// TestSettleDeposit_Surplus tests that cents above the receivables came in the deposit and pay nothing: the receivables keep their amount.
func TestSettleDeposit_Surplus(t *testing.T) {
	uc, m := newUseCase(t)
	m.owes(owed("A", domain.InstallmentStatusPendingSettlement, "", ""))

	in := deposit("REC-SUMUP-A-1")
	in.TotalDepositAmount = money("50.03")

	for _, wrong := range []string{"0", "0.02", "-0.03"} {
		in.Surplus = money(wrong)

		_, err := uc.SettleDeposit(context.Background(), in)
		require.ErrorIs(t, err, ErrSettlementConflict)
	}

	m.midaz.EXPECT().CommitTransaction(whatever, "org", "led", "rec_A")
	m.midaz.EXPECT().PostMultiSourceTransaction(whatever, "org", "led", gomock.Cond(func(tx *domain.MultiSourceTransactionPayload) bool {
		return tx.TotalAmount.Equal(money("50")) && len(tx.Sources) == 1 && tx.Sources[0].AccountAlias == "@rec" &&
			tx.DestinationAccountAlias == domain.ExternalBRLAccountAlias && tx.Metadata["receivables_count"] == 1
	})).Return("MIDAZ-1", nil)
	m.installments.EXPECT().MarkReconciled(whatever, "inst_A", "MIDAZ-1", "group-1", whatever)
	m.openFinance.EXPECT().MarkTransactionProcessed(whatever, "BANK-1", "MIDAZ-1")

	in.Surplus = money("0.03")

	_, err := uc.SettleDeposit(context.Background(), in)
	require.NoError(t, err)
}

// settleFifty settles an installment of 50 with these deductions, and returns what was posted in Midaz.
func settleFifty(t *testing.T, total, surplus, excess string, deductions ...SettlementDeduction) (*domain.MultiSourceTransactionPayload, error) {
	t.Helper()

	uc, m := newUseCase(t)
	inst := owed("A", domain.InstallmentStatusPendingSettlement, "", "")
	inst.MidazReceivableTxID = nil // nothing on hold to commit
	m.owes(inst)
	m.installments.EXPECT().MarkReconciled(whatever, "inst_A", "MIDAZ-1", "group-1", whatever).AnyTimes()
	m.openFinance.EXPECT().MarkTransactionProcessed(whatever, "BANK-1", "MIDAZ-1").AnyTimes()

	var posted *domain.MultiSourceTransactionPayload

	m.midaz.EXPECT().PostMultiSourceTransaction(whatever, "org", "led", whatever).MaxTimes(1).
		DoAndReturn(func(_ context.Context, _, _ string, tx *domain.MultiSourceTransactionPayload) (string, error) {
			posted = tx
			return "MIDAZ-1", nil
		})

	in := deposit("REC-SUMUP-A-1")
	in.TotalDepositAmount, in.Surplus, in.FeeExcess, in.Deductions = money(total), money(surplus), money(excess), deductions
	_, err := uc.SettleDeposit(context.Background(), in)

	return posted, err
}

// TestSettleDeposit_EstimatedFees tests that the fee booked from the agreed rates was a guess: the deposit shows the real one, above or
// below it, and the difference goes to the account of the fees.
func TestSettleDeposit_EstimatedFees(t *testing.T) {
	adjustment := SettlementDeduction{FeeType: FeeTypeMDRAdjustment, ChargedBy: "PAGBANK", Amount: decimal.NewFromInt(2)}

	tx, err := settleFifty(t, "48", "0", "0", adjustment)
	require.NoError(t, err)
	require.Len(t, tx.Deductions, 1)
	assert.Equal(t, domain.MDRAccountAlias("@rec"), tx.Deductions[0].AccountAlias)

	tx, err = settleFifty(t, "51.50", "0", "1.50")
	require.NoError(t, err)
	require.Len(t, tx.Sources, 2)
	assert.Equal(t, domain.MDRAccountAlias("@rec"), tx.Sources[1].AccountAlias)
	assert.Equal(t, "51.5", tx.TotalAmount.String())

	for name, tc := range map[string]struct {
		total, excess string
		deductions    []SettlementDeduction
	}{
		"above and below at once": {"49", "1", []SettlementDeduction{adjustment}},
		"negative":                {"49", "-1", nil},
		"does not add up":         {"51", "2", nil},
		"the deductions leave nothing to be paid": {"0", "0", []SettlementDeduction{{FeeType: "MACHINE_RENTAL", Amount: decimal.NewFromInt(50)}}},
	} {
		tx, err := settleFifty(t, tc.total, "0", tc.excess, tc.deductions...)
		require.ErrorIs(t, err, ErrSettlementConflict, name)
		assert.Nil(t, tx, name)
	}
}

// TestSettleDeposit_LoanRepayment tests that what pays back a loan of the acquirer is not a fee. The external account is never on both
// sides, which Midaz refuses.
func TestSettleDeposit_LoanRepayment(t *testing.T) {
	for name, tc := range map[string]struct{ total, surplus string }{"exact": {"35", "0"}, "with cents of surplus": {"35.02", "0.02"}} {
		t.Run(name, func(t *testing.T) {
			tx, err := settleFifty(t, tc.total, tc.surplus, "0", SettlementDeduction{FeeType: FeeTypeLoanRepayment, ChargedBy: "SUMUP", Amount: money("15")})
			require.NoError(t, err)
			require.Len(t, tx.Sources, 1)
			require.Len(t, tx.Deductions, 1)
			assert.Equal(t, domain.ExternalBRLAccountAlias, tx.Deductions[0].AccountAlias)
			assert.Equal(t, "15", tx.Deductions[0].Amount.String())
			assert.Equal(t, domain.ExternalBRLAccountAlias, tx.DestinationAccountAlias)
		})
	}
}

// TestSettleDeposit_Debits tests the sale undone that the acquirer takes back in the deposit: for what it owes, and once.
func TestSettleDeposit_Debits(t *testing.T) {
	debt := func(amount, takenBy string) *domain.Installment {
		inst := owed("OLD", domain.InstallmentStatusChargeback, "", "")
		if amount != "" {
			inst.AcquirerDebitAmount = ptr(money(amount))
		}

		if takenBy != "" {
			inst.DebitReconciliationID = &takenBy
		}

		return inst
	}

	for name, tc := range map[string]struct {
		debt *domain.Installment
		want error
	}{
		"owed":                            {debt("10", ""), nil},
		"taken by this same decision":     {debt("10", "group-1"), nil},
		"corrected by the merchant since": {debt("9", ""), ErrSettlementConflict},
		"owes nothing":                    {debt("", ""), ErrSettlementConflict},
		"taken by another decision":       {debt("10", "group-0"), ErrSettlementConflict},
	} {
		t.Run(name, func(t *testing.T) {
			uc, m := newUseCase(t)
			m.owes(owed("A", domain.InstallmentStatusPendingSettlement, "", ""), tc.debt)

			if tc.want == nil {
				m.midaz.EXPECT().CommitTransaction(whatever, "org", "led", "rec_A")
				m.midaz.EXPECT().PostMultiSourceTransaction(whatever, "org", "led", whatever).Return("MIDAZ-1", nil)
				m.installments.EXPECT().MarkReconciled(whatever, "inst_A", "MIDAZ-1", "group-1", whatever)
				m.installments.EXPECT().MarkDebitTaken(whatever, "inst_OLD", "group-1", whatever)
				m.openFinance.EXPECT().MarkTransactionProcessed(whatever, "BANK-1", "MIDAZ-1")
			}

			in := deposit("REC-SUMUP-A-1")
			in.TotalDepositAmount = money("40")
			in.Deductions = []SettlementDeduction{{FeeType: "CHARGEBACK", Amount: money("10"), ReceivableCode: "REC-SUMUP-OLD-1"}}

			_, err := uc.SettleDeposit(context.Background(), in)
			require.ErrorIs(t, err, tc.want)
		})
	}

	uc, m := newUseCase(t)
	m.owes(owed("A", domain.InstallmentStatusPendingSettlement, "", ""))

	in := deposit("REC-SUMUP-A-1")
	in.Deductions = []SettlementDeduction{{ReceivableCode: "?"}}

	_, err := uc.SettleDeposit(context.Background(), in)
	require.ErrorIs(t, err, ErrSettlementConflict)
}
