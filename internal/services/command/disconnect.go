package command

import (
	"context"
	"fmt"

	libCommons "github.com/LerianStudio/lib-commons/v2/commons"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
)

// Disconnect erases the key of a connection and stops the sync. The sales already booked stay, and are still settled
// when the acquirer pays them.
func (uc *UseCase) Disconnect(ctx context.Context, connectionID string) error {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "command.disconnect")
	defer span.End()

	conn, err := uc.ConnectionRepo.Find(ctx, connectionID)
	if err != nil {
		return fmt.Errorf("disconnect_acquirer: %w", err)
	}

	stored, err := uc.openCredentials(conn)
	if err != nil {
		return fmt.Errorf("disconnect_acquirer: %w", err)
	}

	encrypted, err := uc.sealCredentials(stored.WithoutSecret())
	if err != nil {
		return fmt.Errorf("disconnect_acquirer: %w", err)
	}

	if err := uc.ConnectionRepo.UpdateCredentials(ctx, conn.ID, encrypted, domain.ConnectionStatusInactive); err != nil {
		return fmt.Errorf("disconnect_acquirer: %w", err)
	}

	return nil
}
