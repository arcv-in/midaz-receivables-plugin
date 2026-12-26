// Package command has what changes something: accounts, connections, sales and settlements.
package command

import (
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/http/out/midaz"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/http/out/openfinance"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/postgres/account"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/postgres/connection"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/postgres/installment"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/postgres/sale"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/providers"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/crypto"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
)

// Options are the choices of who runs the service.
type Options struct {
	// OrganizationID and LedgerID are where everything is posted in Midaz.
	OrganizationID string
	LedgerID       string

	SyncBackfill time.Duration // how far back the first sync of a connection goes
	SyncOverlap  time.Duration // how much of the last window each sync asks for again, for the sales reported late
	SyncWindow   time.Duration // the longest period asked for at once
	SyncPageSize int
}

// UseCase is a struct that aggregates the repositories for simplified access in the use cases.
type UseCase struct {
	AccountRepo     account.Repository
	ConnectionRepo  connection.Repository
	SaleRepo        sale.Repository
	InstallmentRepo installment.Repository
	MidazRepo       midaz.Repository
	OpenFinanceRepo openfinance.Repository
	Providers       *providers.Factory
	Encryptor       crypto.Encryptor
	Options         Options
	// Now is the clock.
	Now func() time.Time

	running sync.Map // connections with a sync in progress
}

// openCredentials decrypts and parses the stored credentials of a connection.
func (uc *UseCase) openCredentials(conn *domain.AcquirerConnection) (*domain.ConnectionCredentials, error) {
	plain, err := uc.Encryptor.Decrypt(conn.CredentialsEncrypted)
	if err != nil {
		return nil, fmt.Errorf("failed decrypting credentials of connection %s: %w", conn.ID, err)
	}

	var creds domain.ConnectionCredentials
	if err := json.Unmarshal(plain, &creds); err != nil {
		return nil, fmt.Errorf("failed parsing credentials of connection %s: %w", conn.ID, err)
	}

	return &creds, nil
}

// sealCredentials encrypts the credentials to be stored.
func (uc *UseCase) sealCredentials(creds domain.ConnectionCredentials) (string, error) {
	plain, err := json.Marshal(creds)
	if err != nil {
		return "", fmt.Errorf("failed to serialize credentials: %w", err)
	}

	encrypted, err := uc.Encryptor.Encrypt(plain)
	if err != nil {
		return "", fmt.Errorf("encryption failed: %w", err)
	}

	return encrypted, nil
}
