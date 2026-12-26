package domain

import (
	"testing"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestReversalCost tests a sale of 100 with a fee of 3, so 97 were deposited. What was lost plus what was given back is what the
// merchant is left without.
func TestReversalCost(t *testing.T) {
	for name, tc := range map[string]struct {
		rule       FeeReturn
		deposited  bool
		lost, owed int64
	}{
		"waiting, fee returned":   {FeeReturnAlways, false, 0, 0},
		"waiting, usual rule":     {FeeReturnBeforeDeposit, false, 0, 0},
		"waiting, fee kept":       {FeeReturnNever, false, 3, 3},
		"deposited, fee returned": {FeeReturnAlways, true, 0, 97},
		"deposited, usual rule":   {FeeReturnBeforeDeposit, true, 3, 100},
		"deposited, fee kept":     {FeeReturnNever, true, 3, 100},
	} {
		t.Run(name, func(t *testing.T) {
			inst := Installment{GrossAmount: decimal.NewFromInt(100), MDRFee: decimal.NewFromInt(3), NetAmount: decimal.NewFromInt(97)}

			if tc.deposited {
				settlement := "settle_tx"
				inst.MidazSettlementTxID = &settlement
			}

			for kind, rule := range map[ReversalKind]ReversalRule{
				ReversalKindCancellation: {Cancellation: tc.rule},
				ReversalKindChargeback:   {Chargeback: tc.rule},
			} {
				lost, debit := inst.ReversalCost(rule.ReturnsFee(kind, inst.Deposited()))
				assert.Equal(t, decimal.NewFromInt(tc.lost).String(), lost.String())

				if tc.owed == 0 {
					assert.Nil(t, debit)
					continue
				}

				require.NotNil(t, debit)
				assert.Equal(t, decimal.NewFromInt(tc.owed).String(), debit.String())
			}
		})
	}
}
