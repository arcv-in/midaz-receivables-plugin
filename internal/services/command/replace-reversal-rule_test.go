package command

import (
	"context"
	"testing"

	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
	"github.com/stretchr/testify/assert"
)

// TestReplaceReversalRule tests that both answers are required.
func TestReplaceReversalRule(t *testing.T) {
	rule := domain.ReversalRule{Cancellation: domain.FeeReturnAlways, Chargeback: domain.FeeReturnNever}

	testSteps(t, func(_ *UseCase, m *mocks) []step {
		return []step{func(err error) { m.connections.EXPECT().UpdateReversalRule(whatever, "conn", rule).Return(err) }}
	}, func(uc *UseCase) error { return uc.ReplaceReversalRule(context.Background(), "conn", rule) })

	uc, _ := newUseCase(t)

	var refusal *domain.Error

	assert.ErrorAs(t, uc.ReplaceReversalRule(context.Background(), "conn", domain.ReversalRule{Cancellation: domain.FeeReturnAlways}), &refusal)
	assert.Equal(t, domain.KindInvalid, refusal.Kind)
}
