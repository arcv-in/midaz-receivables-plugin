package command

import (
	"context"
	"testing"

	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDisconnect tests that disconnecting erases the key and nothing else, and that a new key brings the same connection back.
func TestDisconnect(t *testing.T) {
	uc, m := newUseCase(t)
	uc.Providers.Register(&fakeProvider{acquirer: domain.AcquirerSumUp})

	conn := connected(t, uc, oldCredentials)
	m.connections.EXPECT().Find(whatever, "conn").Return(conn, nil).Times(2)
	m.connections.EXPECT().UpdateCredentials(whatever, "conn", whatever, whatever).Times(2).
		DoAndReturn(func(_ context.Context, _, sealed string, status domain.ConnectionStatus) error {
			conn.CredentialsEncrypted, conn.Status = sealed, status
			return nil
		})

	stored := func() domain.ConnectionCredentials {
		creds, err := uc.openCredentials(conn)
		require.NoError(t, err)

		return *creds
	}

	require.NoError(t, uc.Disconnect(context.Background(), "conn"))
	assert.Equal(t, domain.ConnectionStatusInactive, conn.Status)
	assert.Equal(t, domain.ConnectionCredentials{MerchantCode: "M1", WebhookSecret: "hook"}, stored())

	require.NoError(t, uc.ReplaceSecret(context.Background(), "conn", "new-key"))
	assert.Equal(t, domain.ConnectionStatusActive, conn.Status)
	assert.Equal(t, domain.ConnectionCredentials{APIKey: "new-key", MerchantCode: "M1", WebhookSecret: "hook"}, stored())
}

// TestDisconnect_Failures tests the failure of each step.
func TestDisconnect_Failures(t *testing.T) {
	testSteps(t, func(uc *UseCase, m *mocks) []step {
		return []step{
			func(err error) {
				m.connections.EXPECT().Find(whatever, "conn").Return(connected(t, uc, oldCredentials), err)
			},
			func(err error) {
				m.connections.EXPECT().UpdateCredentials(whatever, "conn", whatever, domain.ConnectionStatusInactive).Return(err)
			},
		}
	}, func(uc *UseCase) error { return uc.Disconnect(context.Background(), "conn") })

	uc, m := newUseCase(t)
	m.connections.EXPECT().Find(whatever, "conn").Return(connected(t, uc, oldCredentials), nil).Times(2)

	uc.Encryptor = brokenEncryptor{opens: uc.Encryptor}
	require.ErrorIs(t, uc.Disconnect(context.Background(), "conn"), errDown)

	uc.Encryptor = brokenEncryptor{}
	require.ErrorIs(t, uc.Disconnect(context.Background(), "conn"), errDown)
}
