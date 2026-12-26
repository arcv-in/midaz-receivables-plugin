package query

import (
	"context"
	"testing"

	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
	"github.com/stretchr/testify/require"
)

// TestGetAccount tests that the account of another company does not exist for the caller, and that a service sees every one.
func TestGetAccount(t *testing.T) {
	for name, tc := range map[string]struct {
		company   string
		err, want error
	}{
		"own":             {companyA, nil, nil},
		"service":         {"", nil, nil},
		"another company": {companyB, nil, domain.ErrAccountNotFound},
		"missing":         {companyA, domain.ErrAccountNotFound, domain.ErrAccountNotFound},
		"database down":   {companyA, errDown, errDown},
	} {
		t.Run(name, func(t *testing.T) {
			uc, m := newUseCase(t)
			m.accounts.EXPECT().Find(whatever, "acc").Return(&domain.ReceivablesAccount{ID: "acc", CompanyID: companyA}, tc.err)

			_, err := uc.GetAccount(context.Background(), tc.company, "acc")
			require.ErrorIs(t, err, tc.want)
		})
	}
}
