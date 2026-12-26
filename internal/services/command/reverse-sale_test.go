package command

import (
	"context"
	"testing"

	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

// pending is an installment of 100 with a fee of 3, booked and not paid yet.
func pending(n int, recTx, fundTx *string) domain.Installment {
	return domain.Installment{
		ID: "inst_" + decimal.NewFromInt(int64(n)).String(), ConnectionID: "conn", ReceivablesAccountID: "acc", Acquirer: domain.AcquirerSumUp,
		NSU: "NSU1", InstallmentNumber: n, GrossAmount: money("100"), MDRFee: money("3"), NetAmount: money("97"),
		Status: domain.InstallmentStatusPendingSettlement, MidazReceivableTxID: recTx, MidazFundingTxID: fundTx,
	}
}

func reversal(kind domain.ReversalKind, numbers ...int) ReverseSaleInput {
	return ReverseSaleInput{ConnectionID: "conn", NSU: "NSU1", Kind: kind, InstallmentNumbers: numbers}
}

// sold finds the installments of the sale, in a connection with the usual rule: the fee comes back before the deposit.
func (m *mocks) sold(installments ...domain.Installment) {
	m.installments.EXPECT().FindBySale(whatever, "conn", "NSU1").Return(installments, nil)
	m.connections.EXPECT().Find(whatever, "conn").MaxTimes(1).Return(&domain.AcquirerConnection{ID: "conn",
		ReversalRule: domain.ReversalRule{Cancellation: domain.FeeReturnBeforeDeposit, Chargeback: domain.FeeReturnBeforeDeposit}}, nil)
}

// TestReverseSale_BeforeTheDeposit tests that the booking and its funding are undone in Midaz, and the failure of each step.
func TestReverseSale_BeforeTheDeposit(t *testing.T) {
	testSteps(t, func(_ *UseCase, m *mocks) []step {
		return []step{
			func(err error) {
				m.installments.EXPECT().FindBySale(whatever, "conn", "NSU1").Return([]domain.Installment{pending(1, ptr("rec_tx"), ptr("fund_tx"))}, err)
			},
			func(err error) {
				m.connections.EXPECT().Find(whatever, "conn").Return(&domain.AcquirerConnection{ReversalRule: domain.ReversalRule{Cancellation: domain.FeeReturnAlways}}, err)
			},
			func(err error) { m.midaz.EXPECT().CancelTransaction(whatever, "org", "led", "rec_tx").Return(err) },
			func(err error) {
				m.midaz.EXPECT().RevertTransaction(whatever, "org", "led", "fund_tx").Return("fund_rev", err)
			},
			func(err error) {
				m.installments.EXPECT().MarkReversed(whatever, "inst_1", domain.InstallmentReversal{
					Status: domain.InstallmentStatusCancelled, Reason: "cliente desistiu", ReversedAt: fixedNow,
				}).Return(err)
			},
		}
	}, func(uc *UseCase) error {
		in := reversal(domain.ReversalKindCancellation)
		in.Reason = " cliente desistiu "

		results, err := uc.ReverseSale(context.Background(), in)
		if err == nil {
			assert.Equal(t, []InstallmentReversalResult{{
				InstallmentID: "inst_1", InstallmentNumber: 1, PreviousStatus: domain.InstallmentStatusPendingSettlement,
				Status: domain.InstallmentStatusCancelled, Action: ReversalActionMidazCancelled,
			}}, results)
		}

		return err
	})
}

// TestReverseSale_AlreadyCommitted tests a pending transaction that a settlement already confirmed: it is reverted instead.
func TestReverseSale_AlreadyCommitted(t *testing.T) {
	for name, tc := range map[string]struct{ reverting, want error }{
		"reverted":          {nil, nil},
		"already reverted":  {domain.ErrMidazTransactionAlreadyReverted, nil},
		"already cancelled": {domain.ErrMidazTransactionNotPending, nil},
		"midaz down":        {errDown, errDown},
	} {
		t.Run(name, func(t *testing.T) {
			uc, m := newUseCase(t)
			m.sold(pending(1, ptr("rec_tx"), ptr("fund_tx")))
			m.midaz.EXPECT().CancelTransaction(whatever, "org", "led", "rec_tx").Return(domain.ErrMidazTransactionNotPending)
			m.midaz.EXPECT().RevertTransaction(whatever, "org", "led", "rec_tx").Return("rec_rev", tc.reverting)

			if tc.want == nil {
				m.midaz.EXPECT().RevertTransaction(whatever, "org", "led", "fund_tx").Return("", domain.ErrMidazTransactionAlreadyReverted)
				m.installments.EXPECT().MarkReversed(whatever, "inst_1", gomock.Cond(func(r domain.InstallmentReversal) bool {
					return r.Status == domain.InstallmentStatusChargeback && r.AcquirerDebitAmount == nil && r.Reason == "CHARGEBACK"
				}))
			}

			_, err := uc.ReverseSale(context.Background(), reversal(domain.ReversalKindChargeback))
			require.ErrorIs(t, err, tc.want)
		})
	}
}

// TestReverseSale_WithoutFundingID tests installments booked before the funding was recorded: the mirrored entry is posted instead.
func TestReverseSale_WithoutFundingID(t *testing.T) {
	for _, want := range []error{nil, errDown} {
		uc, m := newUseCase(t)
		m.sold(pending(2, ptr("rec_tx"), nil))
		m.midaz.EXPECT().CancelTransaction(whatever, "org", "led", "rec_tx")
		m.midaz.EXPECT().PostTransaction(whatever, "org", "led", gomock.Cond(func(tx *domain.MidazTransactionPayload) bool {
			return tx.Code == "UNFUND-SUMUP-NSU1-2@conn" && tx.SourceAccountAlias == "@acquirer_sumup" && tx.DestinationAccountAlias == "@external/BRL" &&
				tx.Amount.Equal(money("100")) && !tx.Pending
		})).Return("unfund_tx", want)

		if want == nil {
			m.installments.EXPECT().MarkReversed(whatever, "inst_2", whatever)
		}

		_, err := uc.ReverseSale(context.Background(), reversal(domain.ReversalKindCancellation))
		require.ErrorIs(t, err, want)
	}
}

// TestReverseSale_AfterTheDeposit tests that nothing is posted once the money is in the bank: the plugin records what the acquirer
// will take back. The merchant can say that the fee came back.
func TestReverseSale_AfterTheDeposit(t *testing.T) {
	for _, tc := range []struct {
		feeReturned *bool
		debt, lost  string
	}{{nil, "100", "3"}, {ptr(true), "97", "0"}} {
		uc, m := newUseCase(t)
		inst := pending(1, ptr("rec_tx"), ptr("fund_tx"))
		inst.Status, inst.MidazSettlementTxID = domain.InstallmentStatusReconciled, ptr("settle_tx")

		m.sold(inst)
		m.installments.EXPECT().MarkReversed(whatever, "inst_1", gomock.Cond(func(r domain.InstallmentReversal) bool {
			return r.Status == domain.InstallmentStatusChargeback && r.AcquirerDebitAmount.Equal(money(tc.debt)) && r.LostFee.Equal(money(tc.lost))
		}))

		in := reversal(domain.ReversalKindChargeback)
		in.FeeReturned = tc.feeReturned

		results, err := uc.ReverseSale(context.Background(), in)
		require.NoError(t, err)
		assert.Equal(t, ReversalActionDebtRecorded, results[0].Action)
	}
}

// TestReverseSale_SomeInstallments tests that only the ones asked for are undone, and only once.
func TestReverseSale_SomeInstallments(t *testing.T) {
	uc, m := newUseCase(t)
	done := pending(1, ptr("rec_1"), ptr("fund_1"))
	done.Status = domain.InstallmentStatusCancelled

	m.sold(done, pending(2, ptr("rec_2"), ptr("fund_2")), pending(3, ptr("rec_3"), ptr("fund_3")))
	m.midaz.EXPECT().CancelTransaction(whatever, "org", "led", "rec_3")
	m.midaz.EXPECT().RevertTransaction(whatever, "org", "led", "fund_3")
	m.installments.EXPECT().MarkReversed(whatever, "inst_3", whatever)

	results, err := uc.ReverseSale(context.Background(), reversal(domain.ReversalKindCancellation, 1, 3, 3))
	require.NoError(t, err)
	require.Len(t, results, 2)
	assert.Equal(t, ReversalActionAlreadyDone, results[0].Action)
	assert.Equal(t, ReversalActionMidazCancelled, results[1].Action)
}

// TestReverseSale_AlreadyUndone tests that repeating the request changes nothing.
func TestReverseSale_AlreadyUndone(t *testing.T) {
	uc, m := newUseCase(t)
	done := pending(1, nil, nil)
	done.Status = domain.InstallmentStatusChargeback
	m.installments.EXPECT().FindBySale(whatever, "conn", "NSU1").Return([]domain.Installment{done}, nil)

	results, err := uc.ReverseSale(context.Background(), reversal(domain.ReversalKindCancellation))
	require.NoError(t, err)
	assert.Equal(t, ReversalActionAlreadyDone, results[0].Action)
	assert.Equal(t, domain.InstallmentStatusChargeback, results[0].Status)
}

// TestReverseSale_Refusals tests requests about sales and installments that do not exist.
func TestReverseSale_Refusals(t *testing.T) {
	uc, m := newUseCase(t)

	_, err := uc.ReverseSale(context.Background(), reversal("REFUND"))
	require.ErrorIs(t, err, ErrReverseInvalidKind)

	_, err = uc.ReverseSale(context.Background(), ReverseSaleInput{ConnectionID: "conn", Kind: domain.ReversalKindCancellation})
	require.ErrorIs(t, err, ErrReverseMissingSale)

	m.sold()
	_, err = uc.ReverseSale(context.Background(), reversal(domain.ReversalKindCancellation))
	require.ErrorIs(t, err, ErrReverseSaleNotFound)

	m.sold(pending(1, nil, nil))
	_, err = uc.ReverseSale(context.Background(), reversal(domain.ReversalKindCancellation, 4))
	require.ErrorIs(t, err, ErrReverseUnknownInstallment)
}
