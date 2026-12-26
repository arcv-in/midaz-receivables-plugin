package command

import (
	"context"
	"fmt"

	libCommons "github.com/LerianStudio/lib-commons/v2/commons"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
)

var (
	// ErrReverseNothingUndone is returned when the sale is still in force.
	ErrReverseNothingUndone = &domain.Error{Kind: domain.KindConflict,
		Message: "reverse_acquirer_sale: no installment of this sale was cancelled or charged back"}
	// ErrReverseDebitTaken is returned when a deposit already said how much the acquirer took.
	ErrReverseDebitTaken = &domain.Error{Kind: domain.KindConflict,
		Message: "reverse_acquirer_sale: the acquirer already took the amount back from a deposit"}
)

// SetFeeReturned corrects what became of the fee of a sale already undone, once the merchant sees it in the
// acquirer. After the acquirer took the amount from a deposit, that deposit is what says how much it was.
func (uc *UseCase) SetFeeReturned(ctx context.Context, connectionID, nsu string, returned bool) error {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "command.set_fee_returned")
	defer span.End()

	installments, err := uc.InstallmentRepo.FindBySale(ctx, connectionID, nsu)
	if err != nil {
		return fmt.Errorf("reverse_acquirer_sale: failed listing installments: %w", err)
	}

	if len(installments) == 0 {
		return ErrReverseSaleNotFound
	}

	var reversed []domain.Installment

	for _, inst := range installments {
		if !undone(inst) {
			continue
		}

		if inst.DebitReconciliationID != nil {
			return ErrReverseDebitTaken
		}

		reversed = append(reversed, inst)
	}

	if len(reversed) == 0 {
		return ErrReverseNothingUndone
	}

	for _, inst := range reversed {
		reversal := domain.InstallmentReversal{Status: inst.Status, ReversedAt: inst.UpdatedAt}

		if inst.ReversalReason != nil {
			reversal.Reason = *inst.ReversalReason
		}

		if inst.ReversedAt != nil {
			reversal.ReversedAt = *inst.ReversedAt
		}

		reversal.LostFee, reversal.AcquirerDebitAmount = inst.ReversalCost(returned)

		if err := uc.InstallmentRepo.MarkReversed(ctx, inst.ID, reversal); err != nil {
			return fmt.Errorf("reverse_acquirer_sale: failed correcting the fee of installment %d: %w", inst.InstallmentNumber, err)
		}
	}

	return nil
}
