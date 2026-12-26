package command

import (
	"context"
	"testing"

	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

// TestSetFeeReturned tests that only the installments undone are corrected, keeping the day and the reason.
func TestSetFeeReturned(t *testing.T) {
	undone := pending(1, ptr("rec_tx"), nil)
	undone.Status, undone.MidazSettlementTxID = domain.InstallmentStatusCancelled, ptr("settle_tx")
	undone.ReversedAt, undone.ReversalReason = &fixedNow, ptr("cliente desistiu")

	testSteps(t, func(_ *UseCase, m *mocks) []step {
		return []step{
			func(err error) {
				m.installments.EXPECT().FindBySale(whatever, "conn", "NSU1").Return([]domain.Installment{undone, pending(2, nil, nil)}, err)
			},
			func(err error) {
				m.installments.EXPECT().MarkReversed(whatever, "inst_1", gomock.Cond(func(r domain.InstallmentReversal) bool {
					return r.Status == domain.InstallmentStatusCancelled && r.Reason == "cliente desistiu" && r.ReversedAt.Equal(fixedNow) &&
						r.LostFee.IsZero() && r.AcquirerDebitAmount.Equal(money("97"))
				})).Return(err)
			},
		}
	}, func(uc *UseCase) error { return uc.SetFeeReturned(context.Background(), "conn", "NSU1", true) })

	taken := undone
	taken.DebitReconciliationID = ptr("decision")

	for _, tc := range []struct {
		installments []domain.Installment
		want         error
	}{
		{nil, ErrReverseSaleNotFound},
		{[]domain.Installment{taken}, ErrReverseDebitTaken},
		{[]domain.Installment{pending(1, nil, nil)}, ErrReverseNothingUndone},
	} {
		uc, m := newUseCase(t)
		m.installments.EXPECT().FindBySale(whatever, "conn", "NSU1").Return(tc.installments, nil)
		require.ErrorIs(t, uc.SetFeeReturned(context.Background(), "conn", "NSU1", true), tc.want)
	}
}
