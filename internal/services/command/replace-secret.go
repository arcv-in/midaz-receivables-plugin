package command

import (
	"context"
	"fmt"
	"strings"

	libCommons "github.com/LerianStudio/lib-commons/v2/commons"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
)

// ErrEmptySecret is returned when the new key is missing.
var ErrEmptySecret = &domain.Error{Kind: domain.KindUnprocessable, Message: "replace_connection_secret: secret is required"}

// ReplaceSecret swaps the key of a connection after checking it with the acquirer. Nothing changes when the acquirer refuses it.
// Sales, watermark and webhook secret are kept, so a disconnected connection resumes where it stopped.
func (uc *UseCase) ReplaceSecret(ctx context.Context, connectionID, secret string) error {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "command.replace_secret")
	defer span.End()

	secret = strings.TrimSpace(secret)
	if secret == "" {
		return ErrEmptySecret
	}

	conn, err := uc.ConnectionRepo.Find(ctx, connectionID)
	if err != nil {
		return fmt.Errorf("replace_connection_secret: %w", err)
	}

	stored, err := uc.openCredentials(conn)
	if err != nil {
		return fmt.Errorf("replace_connection_secret: %w", err)
	}

	creds := stored.WithSecret(conn.AcquirerType, secret)

	provider, err := uc.Providers.Get(conn.AcquirerType)
	if err != nil {
		return fmt.Errorf("replace_connection_secret: %w", err)
	}

	if err := provider.ValidateCredentials(ctx, &creds); err != nil {
		return fmt.Errorf("replace_connection_secret: credential validation failed: %w", err)
	}

	encrypted, err := uc.sealCredentials(creds)
	if err != nil {
		return fmt.Errorf("replace_connection_secret: %w", err)
	}

	if err := uc.ConnectionRepo.UpdateCredentials(ctx, conn.ID, encrypted, domain.ConnectionStatusActive); err != nil {
		return fmt.Errorf("replace_connection_secret: %w", err)
	}

	return nil
}
