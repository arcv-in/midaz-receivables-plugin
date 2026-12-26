package query

import (
	"context"
	"testing"

	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
	"github.com/stretchr/testify/require"
)

// TestGetConnection tests that a connection belongs to the company of its account.
func TestGetConnection(t *testing.T) {
	for name, tc := range map[string]struct {
		company         string
		accountErr      error
		connErr, wanted error
	}{
		"own":                   {companyA, nil, nil, nil},
		"service":               {"", nil, nil, nil},
		"another company":       {companyB, nil, nil, domain.ErrConnectionNotFound},
		"missing":               {companyA, nil, domain.ErrConnectionNotFound, domain.ErrConnectionNotFound},
		"database down":         {companyA, nil, errDown, errDown},
		"down with the account": {companyA, errDown, nil, errDown},
	} {
		t.Run(name, func(t *testing.T) {
			uc, m := newUseCase(t)
			m.connections.EXPECT().Find(whatever, "conn").Return(&domain.AcquirerConnection{ID: "conn", ReceivablesAccountID: "acc"}, tc.connErr)

			if tc.connErr == nil {
				m.accounts.EXPECT().Find(whatever, "acc").Return(&domain.ReceivablesAccount{ID: "acc", CompanyID: companyA}, tc.accountErr)
			}

			_, err := uc.GetConnection(context.Background(), tc.company, "conn")
			require.ErrorIs(t, err, tc.wanted)
		})
	}
}
