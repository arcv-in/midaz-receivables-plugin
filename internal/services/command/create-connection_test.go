package command

import (
	"context"
	"testing"

	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newConnection(creds domain.ConnectionCredentials) CreateConnectionInput {
	return CreateConnectionInput{AgreedRates: testRates, ReceivablesAccountID: "acc", Acquirer: domain.AcquirerSumUp, Credentials: creds}
}

// TestCreateConnection tests that the credentials are stored encrypted, and the failure of each step.
func TestCreateConnection(t *testing.T) {
	var saved *domain.AcquirerConnection

	testSteps(t, func(uc *UseCase, m *mocks) []step {
		uc.Providers.Register(&fakeProvider{acquirer: domain.AcquirerSumUp, keys: []string{"valid_key"}})

		return []step{
			func(err error) {
				m.accounts.EXPECT().Find(whatever, "acc").Return(&domain.ReceivablesAccount{ID: "acc"}, err)
			},
			func(err error) {
				m.connections.EXPECT().FindByAccount(whatever, "acc").Return([]domain.AcquirerConnection{{AcquirerType: domain.AcquirerPagBank}}, err)
			},
			func(err error) {
				m.connections.EXPECT().Create(whatever, whatever).DoAndReturn(func(_ context.Context, conn *domain.AcquirerConnection) error {
					saved = conn
					return err
				})
			},
		}
	}, func(uc *UseCase) error {
		conn, err := uc.CreateConnection(context.Background(), newConnection(domain.ConnectionCredentials{APIKey: "valid_key", MerchantCode: "M100", WebhookSecret: "hook"}))
		if err != nil {
			return err
		}

		assert.Same(t, saved, conn)
		assert.Equal(t, domain.ConnectionStatusActive, conn.Status)
		assert.Equal(t, "SUMUP", conn.DisplayName)
		assert.Equal(t, 60, conn.SyncIntervalMinutes)
		assert.NotContains(t, conn.CredentialsEncrypted, "valid_key")

		creds, err := uc.openCredentials(conn)
		assert.Equal(t, &domain.ConnectionCredentials{APIKey: "valid_key", MerchantCode: "M100", WebhookSecret: "hook"}, creds)

		return err
	})
}

// TestCreateConnection_Refusals tests that nothing is stored without an account, a table of rates and a key that works.
func TestCreateConnection_Refusals(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*CreateConnectionInput)
		want   string
	}{
		"no account":       {func(in *CreateConnectionInput) { in.ReceivablesAccountID = " " }, ErrMissingAccountID.Error()},
		"no rates":         {func(in *CreateConnectionInput) { in.AgreedRates = nil }, domain.ErrNoAgreedRates.Error()},
		"missing account":  {func(in *CreateConnectionInput) { in.ReceivablesAccountID = "missing" }, domain.ErrAccountNotFound.Error()},
		"unknown acquirer": {func(in *CreateConnectionInput) { in.Acquirer = "STONE" }, "STONE"},
		"refused key":      {func(in *CreateConnectionInput) { in.Credentials.APIKey = "bad_key" }, "credential validation failed"},
	} {
		t.Run(name, func(t *testing.T) {
			uc, m := newUseCase(t)
			uc.Providers.Register(&fakeProvider{acquirer: domain.AcquirerSumUp, keys: []string{"valid_key"}})
			m.accounts.EXPECT().Find(whatever, "acc").Return(&domain.ReceivablesAccount{ID: "acc"}, nil).AnyTimes()
			m.accounts.EXPECT().Find(whatever, "missing").Return(nil, domain.ErrAccountNotFound).AnyTimes()

			input := newConnection(domain.ConnectionCredentials{APIKey: "valid_key"})
			tc.change(&input)

			_, err := uc.CreateConnection(context.Background(), input)
			assert.ErrorContains(t, err, tc.want)
		})
	}
}

// TestCreateConnection_SameAcquirerAccount tests that the same acquirer account is not connected twice, which would post every sale twice.
func TestCreateConnection_SameAcquirerAccount(t *testing.T) {
	for name, tc := range map[string]struct {
		creds     domain.ConnectionCredentials
		duplicate bool
	}{
		"same key":               {domain.ConnectionCredentials{APIKey: "key-1"}, true},
		"same key, other field":  {domain.ConnectionCredentials{APIKey: "key-1", MerchantCode: "M2"}, true},
		"same merchant, new key": {domain.ConnectionCredentials{APIKey: "key-2", MerchantCode: "M1"}, true},
		"another account":        {domain.ConnectionCredentials{APIKey: "key-2"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			uc, m := newUseCase(t)
			uc.Providers.Register(&fakeProvider{acquirer: domain.AcquirerSumUp})

			stored := connected(t, uc, domain.ConnectionCredentials{APIKey: "key-1", MerchantCode: "M1"})
			m.accounts.EXPECT().Find(whatever, "acc")
			m.connections.EXPECT().FindByAccount(whatever, "acc").Return([]domain.AcquirerConnection{*stored}, nil)

			if tc.duplicate {
				_, err := uc.CreateConnection(context.Background(), newConnection(tc.creds))
				assert.ErrorIs(t, err, ErrDuplicateConnection)

				return
			}

			m.connections.EXPECT().Create(whatever, whatever)

			_, err := uc.CreateConnection(context.Background(), newConnection(tc.creds))
			assert.NoError(t, err)
		})
	}
}

// TestCreateConnection_AfterADisconnection tests that the person says it is another account: the erased key cannot tell.
func TestCreateConnection_AfterADisconnection(t *testing.T) {
	uc, m := newUseCase(t)
	uc.Providers.Register(&fakeProvider{acquirer: domain.AcquirerSumUp})

	stored := connected(t, uc, domain.ConnectionCredentials{WebhookSecret: "hook"})
	stored.Status = domain.ConnectionStatusInactive

	m.accounts.EXPECT().Find(whatever, "acc").Times(2)
	m.connections.EXPECT().FindByAccount(whatever, "acc").Return([]domain.AcquirerConnection{*stored}, nil).Times(2)

	input := newConnection(domain.ConnectionCredentials{APIKey: "new-key"})
	_, err := uc.CreateConnection(context.Background(), input)
	require.ErrorIs(t, err, ErrDisconnectedConnection)

	m.connections.EXPECT().Create(whatever, whatever)

	input.AnotherAccount = true
	_, err = uc.CreateConnection(context.Background(), input)
	require.NoError(t, err)
}

// TestCreateConnection_Encryption tests that nothing is stored when the credentials can not be opened or sealed.
func TestCreateConnection_Encryption(t *testing.T) {
	uc, m := newUseCase(t)
	uc.Providers.Register(&fakeProvider{acquirer: domain.AcquirerSumUp})

	stored := connected(t, uc, domain.ConnectionCredentials{APIKey: "key-1"})
	uc.Encryptor = brokenEncryptor{}

	m.accounts.EXPECT().Find(whatever, "acc").Times(2)
	m.connections.EXPECT().FindByAccount(whatever, "acc").Return([]domain.AcquirerConnection{*stored}, nil)

	_, err := uc.CreateConnection(context.Background(), newConnection(domain.ConnectionCredentials{APIKey: "key-2"}))
	require.ErrorIs(t, err, errDown)

	m.connections.EXPECT().FindByAccount(whatever, "acc")

	_, err = uc.CreateConnection(context.Background(), newConnection(domain.ConnectionCredentials{APIKey: "key-2"}))
	require.ErrorIs(t, err, errDown)
}
