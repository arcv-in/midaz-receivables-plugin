package command

import (
	"context"
	"testing"

	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var oldCredentials = domain.ConnectionCredentials{APIKey: "old-key", MerchantCode: "M1", WebhookSecret: "hook"}

// TestReplaceSecret tests that everything but the key is kept, and the failure of each step.
func TestReplaceSecret(t *testing.T) {
	testSteps(t, func(uc *UseCase, m *mocks) []step {
		uc.Providers.Register(&fakeProvider{acquirer: domain.AcquirerSumUp, keys: []string{"new-key"}})

		return []step{
			func(err error) {
				m.connections.EXPECT().Find(whatever, "conn").Return(connected(t, uc, oldCredentials), err)
			},
			func(err error) {
				m.connections.EXPECT().UpdateCredentials(whatever, "conn", whatever, domain.ConnectionStatusActive).
					DoAndReturn(func(_ context.Context, _, sealed string, _ domain.ConnectionStatus) error {
						creds, openErr := uc.openCredentials(&domain.AcquirerConnection{CredentialsEncrypted: sealed})
						require.NoError(t, openErr)
						assert.Equal(t, &domain.ConnectionCredentials{APIKey: "new-key", MerchantCode: "M1", WebhookSecret: "hook"}, creds)

						return err
					})
			},
		}
	}, func(uc *UseCase) error { return uc.ReplaceSecret(context.Background(), "conn", " new-key ") })
}

// TestReplaceSecret_Refusals tests that nothing changes with a key that does not work.
func TestReplaceSecret_Refusals(t *testing.T) {
	uc, m := newUseCase(t)
	require.ErrorIs(t, uc.ReplaceSecret(context.Background(), "conn", " "), ErrEmptySecret)

	conn := connected(t, uc, oldCredentials)
	m.connections.EXPECT().Find(whatever, "conn").Return(conn, nil).AnyTimes()
	require.ErrorContains(t, uc.ReplaceSecret(context.Background(), "conn", "new-key"), "SUMUP") // nobody registered

	uc.Providers.Register(&fakeProvider{acquirer: domain.AcquirerSumUp, keys: []string{"new-key"}})
	require.ErrorContains(t, uc.ReplaceSecret(context.Background(), "conn", "refused"), "credential validation failed")

	uc.Encryptor = brokenEncryptor{opens: uc.Encryptor}
	require.ErrorIs(t, uc.ReplaceSecret(context.Background(), "conn", "new-key"), errDown)

	uc.Encryptor = brokenEncryptor{}
	require.ErrorIs(t, uc.ReplaceSecret(context.Background(), "conn", "new-key"), errDown)
}
