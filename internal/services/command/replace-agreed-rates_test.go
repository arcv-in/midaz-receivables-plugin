package command

import (
	"context"
	"testing"

	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
	"github.com/stretchr/testify/assert"
)

// TestReplaceAgreedRates tests that the table is required, and stored whole.
func TestReplaceAgreedRates(t *testing.T) {
	testSteps(t, func(_ *UseCase, m *mocks) []step {
		return []step{func(err error) { m.connections.EXPECT().UpdateAgreedRates(whatever, "conn", testRates).Return(err) }}
	}, func(uc *UseCase) error { return uc.ReplaceAgreedRates(context.Background(), "conn", testRates) })

	uc, _ := newUseCase(t)

	var refusal *domain.Error

	assert.ErrorAs(t, uc.ReplaceAgreedRates(context.Background(), "conn", nil), &refusal)
	assert.Equal(t, domain.KindInvalid, refusal.Kind)
}
