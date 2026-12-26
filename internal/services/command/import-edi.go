package command

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	libCommons "github.com/LerianStudio/lib-commons/v2/commons"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/providers/aditum"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
)

var (
	// ErrEdiNotAditumConnection is returned when the file goes to a connection of another acquirer.
	ErrEdiNotAditumConnection = &domain.Error{Kind: domain.KindUnprocessable, Message: "import_aditum_edi: connection is not an Aditum connection"}
	// ErrEdiInvalidFile is returned when the file has nothing of the layout.
	ErrEdiInvalidFile = &domain.Error{Kind: domain.KindUnprocessable, Message: "import_aditum_edi: not an EDI 3.2 file (no A0 header and no CV records)"}
	// ErrEdiMerchantMismatch is returned when the file belongs to somebody else.
	ErrEdiMerchantMismatch = &domain.Error{Kind: domain.KindUnprocessable, Message: "import_aditum_edi: EDI file belongs to another merchant document"}
	// ErrEdiHasErrors is returned, with the full result, when the file was processed but some records could not be applied.
	ErrEdiHasErrors = &domain.Error{Kind: domain.KindUnprocessable, Message: "import_aditum_edi: some EDI records could not be applied"}
)

// EdiImportIssue is a record-level problem or divergence found while importing an EDI file.
type EdiImportIssue struct {
	NSU               string `json:"nsu"`
	InstallmentNumber int    `json:"installmentNumber,omitempty"`
	Message           string `json:"message"`
}

// EdiImportResult summarizes the import of one EDI 3.2 file.
type EdiImportResult struct {
	ConnectionID   string           `json:"connectionId"`
	FileName       string           `json:"fileName,omitempty"`
	MovementID     string           `json:"movementId,omitempty"`
	GenerationDate *time.Time       `json:"generationDate,omitempty"`
	Records        int              `json:"records"`
	Sales          int              `json:"sales"`
	Ingested       int              `json:"ingested"`    // sales booked from the EDI (unknown before)
	Rescheduled    int              `json:"rescheduled"` // installments whose settlement date was updated
	Unchanged      int              `json:"unchanged"`
	Divergences    []EdiImportIssue `json:"divergences,omitempty"` // EDI amount differs from what was booked
	Errors         []EdiImportIssue `json:"errors,omitempty"`
}

func (r *EdiImportResult) addError(nsu string, number int, message string) {
	r.Errors = append(r.Errors, EdiImportIssue{NSU: nsu, InstallmentNumber: number, Message: message})
}

// ImportEdi applies an Aditum EDI 3.2 file (ArquivoDoDia) to a connection.
//
// The EDI is the acquirer's settlement agenda, so for each CV record:
//   - installment already booked, same gross amount: its expected settlement date is set
//     to the EDI date (if different);
//   - installment already booked, different gross amount: reported as a divergence and
//     left untouched, because the Midaz pending transaction was posted with the old value;
//   - sale unknown and every installment present in the file: the sale is booked from
//     the EDI through the normal ingestion (local record + Midaz D+0 postings);
//   - sale unknown and only some installments in the file: reported as an error, since a
//     partial sale cannot be booked; the charges sync must bring it first.
//
// Re-importing the same file is safe: everything then counts as unchanged.
func (uc *UseCase) ImportEdi(ctx context.Context, connectionID, fileName string, file io.Reader) (*EdiImportResult, error) {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "command.import_edi")
	defer span.End()

	conn, err := uc.ConnectionRepo.Find(ctx, connectionID)
	if err != nil {
		return nil, fmt.Errorf("import_aditum_edi: failed looking up connection %s: %w", connectionID, err)
	}

	if conn.AcquirerType != domain.AcquirerAditum {
		return nil, fmt.Errorf("%w: %s is %s", ErrEdiNotAditumConnection, conn.ID, conn.AcquirerType)
	}

	if !conn.IsActive() {
		return nil, fmt.Errorf("%w: %s is %s", ErrConnectionInactive, conn.ID, conn.Status)
	}

	edi, err := aditum.ParseEdiLayout32(file)
	if err != nil {
		return nil, fmt.Errorf("import_aditum_edi: %w", err)
	}

	if edi.GenerationDate.IsZero() && len(edi.SalesRecords) == 0 {
		return nil, ErrEdiInvalidFile
	}

	if err := uc.checkMerchant(conn, edi); err != nil {
		return nil, err
	}

	sales, refused := aditum.ConvertEdiToSales(edi)
	result := &EdiImportResult{ConnectionID: conn.ID, FileName: fileName, MovementID: edi.MovementID, Records: len(edi.SalesRecords), Sales: len(sales)}

	if !edi.GenerationDate.IsZero() {
		result.GenerationDate = &edi.GenerationDate
	}

	for _, record := range refused {
		result.addError(record.NSU, record.InstallmentNumber, record.Error)
	}

	for i := range sales {
		if err := ctx.Err(); err != nil {
			return result, fmt.Errorf("import_aditum_edi: stopped: %w", err)
		}

		if err := uc.applyEdiSale(ctx, conn, &sales[i], result); err != nil {
			result.addError(sales[i].Sale.NSU, 0, err.Error())
		}
	}

	if len(result.Errors) > 0 {
		return result, fmt.Errorf("%w: %d error(s), first: NSU %s: %s",
			ErrEdiHasErrors, len(result.Errors), result.Errors[0].NSU, result.Errors[0].Message)
	}

	return result, nil
}

func (uc *UseCase) applyEdiSale(ctx context.Context, conn *domain.AcquirerConnection, ediSale *aditum.EdiSale, result *EdiImportResult) error {
	sale := &ediSale.Sale

	nsu, booked, err := uc.findBooked(ctx, sale)
	if err != nil {
		return err
	}

	if len(booked) > 0 {
		return uc.rescheduleSale(ctx, conn, nsu, booked, sale, result)
	}

	if !ediSale.Complete {
		return fmt.Errorf("sale not found and the file holds only %d of %d installments; sync the connection's charges first",
			len(sale.Installments), sale.InstallmentsCount)
	}

	sale.ConnectionID = conn.ID
	sale.ReceivablesAccountID = conn.ReceivablesAccountID

	if err := uc.IngestSale(ctx, sale); err != nil {
		return fmt.Errorf("failed booking sale from EDI: %w", err)
	}

	result.Ingested++

	return nil
}

// rescheduleSale moves the installments still to be paid to the dates of the file.
func (uc *UseCase) rescheduleSale(ctx context.Context, conn *domain.AcquirerConnection, nsu string, booked map[int]*domain.Installment, agenda *domain.Sale, result *EdiImportResult) error {
	var moved []domain.Installment

	for _, inst := range agenda.Installments {
		current, ok := booked[inst.InstallmentNumber]

		switch {
		case !ok:
			result.addError(agenda.NSU, inst.InstallmentNumber, "installment missing from a sale that is already booked")
		case current.ConnectionID != conn.ID:
			result.addError(agenda.NSU, inst.InstallmentNumber, fmt.Sprintf("installment belongs to connection %s", current.ConnectionID))
		case !current.GrossAmount.Equal(inst.GrossAmount):
			result.Divergences = append(result.Divergences, EdiImportIssue{
				NSU: nsu, InstallmentNumber: inst.InstallmentNumber,
				Message: fmt.Sprintf("EDI gross %s differs from booked gross %s; settlement date not changed",
					inst.GrossAmount.StringFixed(2), current.GrossAmount.StringFixed(2)),
			})
		case current.Status != domain.InstallmentStatusPendingSettlement && current.Status != domain.InstallmentStatusOverdue,
			sameDay(current.ExpectedSettlementDate, inst.ExpectedSettlementDate):
			result.Unchanged++
		default:
			updated := *current
			updated.ExpectedSettlementDate = inst.ExpectedSettlementDate
			moved = append(moved, updated)
		}
	}

	if len(moved) == 0 {
		return nil
	}

	stored, err := uc.SaleRepo.FindByNSU(ctx, conn.ID, nsu)
	if err != nil {
		return fmt.Errorf("failed loading booked sale to update its agenda: %w", err)
	}

	stored.Installments = moved

	if err := uc.SaleRepo.Save(ctx, stored); err != nil {
		return fmt.Errorf("failed updating settlement dates: %w", err)
	}

	result.Rescheduled += len(moved)

	return nil
}

// findBooked looks the sale's installments up by NSU, also trying the NSU
// without the EDI's zero padding (the charges API may report it unpadded). It returns
// the NSU variant that matched and the installments found, keyed by number.
func (uc *UseCase) findBooked(ctx context.Context, sale *domain.Sale) (string, map[int]*domain.Installment, error) {
	variants := []string{sale.NSU}
	if trimmed := strings.TrimLeft(sale.NSU, "0"); trimmed != "" && trimmed != sale.NSU {
		variants = append(variants, trimmed)
	}

	for _, nsu := range variants {
		found := make(map[int]*domain.Installment)

		for _, inst := range sale.Installments {
			stored, err := uc.InstallmentRepo.Find(ctx, domain.ReceivableRef{
				ConnectionID: sale.ConnectionID, Acquirer: domain.AcquirerAditum, NSU: nsu, InstallmentNumber: inst.InstallmentNumber,
			})
			if errors.Is(err, domain.ErrInstallmentNotFound) {
				continue
			}

			if err != nil {
				return "", nil, fmt.Errorf("looking up installment %d: %w", inst.InstallmentNumber, err)
			}

			found[inst.InstallmentNumber] = stored
		}

		if len(found) > 0 {
			return nsu, found, nil
		}
	}

	return "", nil, nil
}

// checkMerchant rejects a file whose CV records belong to another merchant document, when
// the connection's credentials declare one (merchant_credential, merchant_document or cnpj).
func (uc *UseCase) checkMerchant(conn *domain.AcquirerConnection, edi *aditum.EdiFile32) error {
	creds, err := uc.openCredentials(conn)
	if err != nil {
		return fmt.Errorf("import_aditum_edi: %w", err)
	}

	expected := ""

	for _, key := range []string{"merchant_credential", "merchant_document", "cnpj"} {
		if value, ok := creds.AdditionalProperties[key].(string); ok && strings.TrimSpace(value) != "" {
			expected = normalizeDocument(value)

			break
		}
	}

	if expected == "" {
		return nil
	}

	for _, record := range edi.SalesRecords {
		if document := normalizeDocument(record.MerchantDocument); document != "" && document != expected {
			return fmt.Errorf("%w: file has %s, connection expects %s", ErrEdiMerchantMismatch, document, expected)
		}
	}

	return nil
}

// normalizeDocument leaves only the digits, without the zeros on the left.
func normalizeDocument(document string) string {
	digits := strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}

		return -1
	}, document)

	return strings.TrimLeft(digits, "0")
}

func sameDay(a, b time.Time) bool {
	return a.UTC().Format("2006-01-02") == b.UTC().Format("2006-01-02")
}
