package command

import (
	"context"
	"fmt"
	"strings"

	libCommons "github.com/LerianStudio/lib-commons/v2/commons"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
)

const defaultSyncIntervalMinutes = 60

var (
	// ErrMissingAccountID is returned when the connection has no receivables account to go to.
	ErrMissingAccountID = &domain.Error{Kind: domain.KindUnprocessable, Message: "create_acquirer_connection: receivables_account_id is required"}
	// ErrDuplicateConnection protects the ledger: the same acquirer account connected twice would have
	// every sale posted twice.
	ErrDuplicateConnection = &domain.Error{Kind: domain.KindConflict, Message: "acquirer account is already connected"}
	// ErrDisconnectedConnection: the new key may open an account that was disconnected, which the erased
	// key can no longer tell. That one has to be reconnected, or its sales would be posted twice.
	ErrDisconnectedConnection = &domain.Error{Kind: domain.KindConflict,
		Message: "this acquirer has a disconnected connection: reconnect it, or send anotherAccount for a different account"}
)

// CreateConnectionInput is an acquirer to be connected to a receivables account.
type CreateConnectionInput struct {
	ReceivablesAccountID string                       `json:"receivablesAccountId"`
	Acquirer             domain.AcquirerType          `json:"acquirer"`
	DisplayName          string                       `json:"displayName"`
	Credentials          domain.ConnectionCredentials `json:"credentials"`
	AutoSyncEnabled      bool                         `json:"autoSyncEnabled"`
	SyncIntervalMinutes  int                          `json:"syncIntervalMinutes"`
	AgreedRates          []domain.AgreedRate          `json:"agreedRates"`
	AnotherAccount       bool                         `json:"anotherAccount,omitempty"` // see ErrDisconnectedConnection
}

// CreateConnection stores the connection once the acquirer accepts its credentials.
func (uc *UseCase) CreateConnection(ctx context.Context, input CreateConnectionInput) (*domain.AcquirerConnection, error) {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "command.create_connection")
	defer span.End()

	if strings.TrimSpace(input.ReceivablesAccountID) == "" {
		return nil, ErrMissingAccountID
	}

	if err := domain.ValidateAgreedRates(input.AgreedRates); err != nil {
		return nil, fmt.Errorf("create_acquirer_connection: %w", err)
	}

	if _, err := uc.AccountRepo.Find(ctx, input.ReceivablesAccountID); err != nil {
		return nil, fmt.Errorf("create_acquirer_connection: failed looking up parent account: %w", err)
	}

	provider, err := uc.Providers.Get(input.Acquirer)
	if err != nil {
		return nil, fmt.Errorf("create_acquirer_connection: %w", err)
	}

	if err := provider.ValidateCredentials(ctx, &input.Credentials); err != nil {
		return nil, fmt.Errorf("create_acquirer_connection: credential validation failed: %w", err)
	}

	if err := uc.refuseDuplicate(ctx, input); err != nil {
		return nil, fmt.Errorf("create_acquirer_connection: %w", err)
	}

	encrypted, err := uc.sealCredentials(input.Credentials)
	if err != nil {
		return nil, fmt.Errorf("create_acquirer_connection: %w", err)
	}

	conn := &domain.AcquirerConnection{
		ReceivablesAccountID: input.ReceivablesAccountID,
		AcquirerType:         input.Acquirer,
		DisplayName:          input.DisplayName,
		CredentialsEncrypted: encrypted,
		Status:               domain.ConnectionStatusActive,
		AutoSyncEnabled:      input.AutoSyncEnabled,
		SyncIntervalMinutes:  input.SyncIntervalMinutes,
		AgreedRates:          input.AgreedRates,
	}

	if conn.DisplayName == "" {
		conn.DisplayName = string(input.Acquirer)
	}

	if conn.SyncIntervalMinutes <= 0 {
		conn.SyncIntervalMinutes = defaultSyncIntervalMinutes
	}

	if err := uc.ConnectionRepo.Create(ctx, conn); err != nil {
		return nil, fmt.Errorf("create_acquirer_connection: failed to save connection: %w", err)
	}

	return conn, nil
}

func (uc *UseCase) refuseDuplicate(ctx context.Context, input CreateConnectionInput) error {
	connections, err := uc.ConnectionRepo.FindByAccount(ctx, input.ReceivablesAccountID)
	if err != nil {
		return fmt.Errorf("failed listing connections: %w", err)
	}

	for i := range connections {
		if connections[i].AcquirerType != input.Acquirer {
			continue
		}

		stored, err := uc.openCredentials(&connections[i])
		if err != nil {
			return err
		}

		if stored.SameAccount(&input.Credentials) {
			return ErrDuplicateConnection
		}

		if connections[i].Status == domain.ConnectionStatusInactive && !input.AnotherAccount {
			return ErrDisconnectedConnection
		}
	}

	return nil
}
