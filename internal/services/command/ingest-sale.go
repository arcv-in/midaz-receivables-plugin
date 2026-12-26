package command

import (
	"context"
	"errors"
	"fmt"
	"strings"

	libCommons "github.com/LerianStudio/lib-commons/v2/commons"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
)

var (
	// ErrEmptyConnectionID is returned when nobody knows which connection the sale came from.
	ErrEmptyConnectionID = &domain.Error{Kind: domain.KindUnprocessable, Message: "ingest_acquirer_sale: connection_id is required"}
	// ErrZeroGrossAmount is returned when the sale has no amount.
	ErrZeroGrossAmount = &domain.Error{Kind: domain.KindUnprocessable, Message: "ingest_acquirer_sale: gross amount must be greater than zero"}
	// ErrZeroInstallments is returned when the sale has nothing to be paid.
	ErrZeroInstallments = &domain.Error{Kind: domain.KindUnprocessable, Message: "ingest_acquirer_sale: installments count must be at least 1"}
)

// IngestSale stores a sale and books what each installment still has to be paid in Midaz.
//
// It is safe to repeat: the repository returns each installment as it is stored, so on a reprocessed sale (manual sync or
// re-delivered webhook) the transactions already posted are skipped.
func (uc *UseCase) IngestSale(ctx context.Context, sale *domain.Sale) error {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "command.ingest_sale")
	defer span.End()

	if strings.TrimSpace(sale.ConnectionID) == "" {
		return ErrEmptyConnectionID
	}

	if !sale.GrossAmount.IsPositive() {
		return ErrZeroGrossAmount
	}

	if sale.InstallmentsCount <= 0 || len(sale.Installments) == 0 {
		return ErrZeroInstallments
	}

	conn, err := uc.ConnectionRepo.Find(ctx, sale.ConnectionID)
	if err != nil {
		return fmt.Errorf("ingest_acquirer_sale: failed looking up connection: %w", err)
	}

	account, err := uc.AccountRepo.Find(ctx, conn.ReceivablesAccountID)
	if err != nil {
		return fmt.Errorf("ingest_acquirer_sale: failed looking up account: %w", err)
	}

	sale.ReceivablesAccountID = account.ID

	for i := range sale.Installments {
		sale.Installments[i].ReceivablesAccountID = account.ID
		sale.Installments[i].ConnectionID = conn.ID
		sale.Installments[i].Acquirer = sale.Acquirer
		sale.Installments[i].NSU = sale.NSU
	}

	if sale.FeeMissing {
		if err := uc.estimateFee(ctx, conn, sale); err != nil {
			return fmt.Errorf("ingest_acquirer_sale: %w", err)
		}
	}

	if err := uc.SaleRepo.Save(ctx, sale); err != nil {
		return fmt.Errorf("ingest_acquirer_sale: failed saving sale and installments: %w", err)
	}

	for i := range sale.Installments {
		inst := &sale.Installments[i]

		// The pending receivable exists in Midaz, and therefore its funding too. It covers the installments already settled as well.
		if hasTxID(inst.MidazReceivableTxID) {
			continue
		}

		// A previous run may have funded it and failed before booking it.
		if !hasTxID(inst.MidazFundingTxID) {
			if err := uc.fundAcquirer(ctx, sale, inst); err != nil {
				return err
			}
		}

		if err := uc.bookReceivable(ctx, sale, inst, account); err != nil {
			return err
		}
	}

	return nil
}

// estimateFee fills in the fee the acquirer did not send, from the agreed rates. A sale already stored keeps
// its fee: the rates may have changed since, and its transactions may already be in Midaz.
func (uc *UseCase) estimateFee(ctx context.Context, conn *domain.AcquirerConnection, sale *domain.Sale) error {
	stored, err := uc.SaleRepo.FindByNSU(ctx, conn.ID, sale.NSU)
	if err == nil {
		sale.SetFee(stored.TotalMDRFee)
		sale.FeeEstimated = stored.FeeEstimated

		return nil
	}

	if !errors.Is(err, domain.ErrSaleNotFound) {
		return fmt.Errorf("failed looking up sale: %w", err)
	}

	fee, err := domain.EstimateFee(conn.AgreedRates, sale)
	if err != nil {
		return err
	}

	sale.SetFee(fee)
	sale.FeeEstimated = true

	return nil
}

// fundAcquirer brings the money of the sale from @external/BRL to the internal account of the acquirer. The origin is
// identified by the metadata, not by a dedicated external account.
func (uc *UseCase) fundAcquirer(ctx context.Context, sale *domain.Sale, inst *domain.Installment) error {
	txID, err := uc.MidazRepo.PostTransaction(ctx, uc.Options.OrganizationID, uc.Options.LedgerID, &domain.MidazTransactionPayload{
		ChartOfAccountsGroupName: "ACQUIRER_FUNDING",
		Description: fmt.Sprintf("Funding %s Acquirer Liquidity for Sale NSU %s (Installment %d/%d)",
			sale.Acquirer, sale.NSU, inst.InstallmentNumber, sale.InstallmentsCount),
		Code:                    inst.DeterministicFundingCode(),
		Amount:                  inst.GrossAmount,
		SourceAccountAlias:      domain.ExternalBRLAccountAlias,
		DestinationAccountAlias: domain.AcquirerInternalAccountAlias(sale.Acquirer),
		Metadata: map[string]any{
			"origin":             "acquirer",
			"acquirer":           string(sale.Acquirer),
			"nsu":                sale.NSU,
			"installment_number": inst.InstallmentNumber,
		},
	})
	if err != nil {
		return fmt.Errorf("ingest_acquirer_sale: failed posting funding transaction for installment %d: %w", inst.InstallmentNumber, err)
	}

	inst.MidazFundingTxID = &txID

	if err := uc.InstallmentRepo.UpdateFundingTxID(ctx, inst.ID, txID); err != nil {
		return fmt.Errorf("ingest_acquirer_sale: funding transaction %s posted but not recorded for installment %d: %w", txID, inst.InstallmentNumber, err)
	}

	return nil
}

// bookReceivable leaves the money on hold in the account of the acquirer, until a deposit pays it to the receivables account.
func (uc *UseCase) bookReceivable(ctx context.Context, sale *domain.Sale, inst *domain.Installment, account *domain.ReceivablesAccount) error {
	txID, err := uc.MidazRepo.PostTransaction(ctx, uc.Options.OrganizationID, uc.Options.LedgerID, &domain.MidazTransactionPayload{
		ChartOfAccountsGroupName: "ACQUIRER_RECEIVABLES",
		Description: fmt.Sprintf("%s Card Receivable - Installment %d/%d (NSU: %s)",
			sale.Acquirer, inst.InstallmentNumber, sale.InstallmentsCount, sale.NSU),
		Code:                    inst.DeterministicReceivableCode(),
		Amount:                  inst.GrossAmount,
		FeeAmount:               inst.MDRFee,
		FeeAccountAlias:         mdrAlias(account),
		SourceAccountAlias:      domain.AcquirerInternalAccountAlias(sale.Acquirer),
		DestinationAccountAlias: account.AccountAlias,
		Pending:                 true,
		Metadata: map[string]any{
			"acquirer":                 string(sale.Acquirer),
			"connection_id":            sale.ConnectionID,
			"receivables_account_id":   account.ID,
			"nsu":                      sale.NSU,
			"tid":                      sale.TID,
			"installment_number":       inst.InstallmentNumber,
			"total_installments":       sale.InstallmentsCount,
			"gross_amount":             inst.GrossAmount.StringFixed(2),
			"mdr_fee":                  inst.MDRFee.StringFixed(2),
			"net_amount":               inst.NetAmount.StringFixed(2),
			"expected_settlement_date": inst.ExpectedSettlementDate.Format("2006-01-02"),
			"reason":                   "mdr_discount",
			"charged_by":               string(sale.Acquirer),
		},
	})
	if err != nil {
		return fmt.Errorf("ingest_acquirer_sale: failed posting D+0 pending transaction for installment %d: %w", inst.InstallmentNumber, err)
	}

	inst.MidazReceivableTxID = &txID

	if err := uc.InstallmentRepo.UpdateReceivableTxID(ctx, inst.ID, txID); err != nil {
		return fmt.Errorf("ingest_acquirer_sale: pending transaction %s posted but not recorded for installment %d: %w", txID, inst.InstallmentNumber, err)
	}

	return nil
}

// mdrAlias is where the fees of the sales of an account go.
func mdrAlias(account *domain.ReceivablesAccount) string {
	if account.MDRRevenueAccountAlias != "" {
		return account.MDRRevenueAccountAlias
	}

	return domain.MDRAccountAlias(account.AccountAlias)
}

func hasTxID(id *string) bool { return id != nil && strings.TrimSpace(*id) != "" }
