package command

import (
	"context"
	"testing"
	"time"

	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

var merchantB = domain.ReceivablesAccount{ID: "acc", AccountAlias: "@merchant_b_receivables", MDRRevenueAccountAlias: "@merchant_b_receivables_mdr"}

// saleOf is a SumUp sale of 100 per installment, with a fee of 3 in each one.
func saleOf(nsu string, installments int) *domain.Sale {
	count := decimal.NewFromInt(int64(installments))
	sale := &domain.Sale{
		ConnectionID: "conn", Acquirer: domain.AcquirerSumUp, NSU: nsu, InstallmentsCount: installments,
		SaleDate:    time.Date(2026, 7, 10, 15, 30, 0, 0, time.UTC),
		GrossAmount: count.Mul(money("100")), TotalMDRFee: count.Mul(money("3")), TotalNetAmount: count.Mul(money("97")),
	}

	for n := 1; n <= installments; n++ {
		sale.Installments = append(sale.Installments, domain.Installment{
			ID: "inst_" + decimal.NewFromInt(int64(n)).String(), InstallmentNumber: n, GrossAmount: money("100"), MDRFee: money("3"), NetAmount: money("97"),
			ExpectedSettlementDate: sale.SaleDate.AddDate(0, 0, 30*n),
		})
	}

	return sale
}

// saleOfMerchantB finds the connection and the account of the sales.
func (m *mocks) saleOfMerchantB() {
	m.connections.EXPECT().Find(whatever, "conn").Return(&domain.AcquirerConnection{ID: "conn", ReceivablesAccountID: "acc"}, nil)
	m.accounts.EXPECT().Find(whatever, "acc").Return(&merchantB, nil)
}

func funding(code string) gomock.Matcher {
	return gomock.Cond(func(tx *domain.MidazTransactionPayload) bool {
		return tx.Code == code && tx.SourceAccountAlias == domain.ExternalBRLAccountAlias && tx.DestinationAccountAlias == "@acquirer_sumup" &&
			tx.Metadata["origin"] == "acquirer" && tx.Metadata["acquirer"] == "SUMUP" && tx.Amount.Equal(money("100")) && !tx.Pending
	})
}

func receivable(code string) gomock.Matcher {
	return gomock.Cond(func(tx *domain.MidazTransactionPayload) bool {
		return tx.Code == code && tx.SourceAccountAlias == "@acquirer_sumup" && tx.DestinationAccountAlias == "@merchant_b_receivables" &&
			tx.FeeAccountAlias == "@merchant_b_receivables_mdr" && tx.Amount.Equal(money("100")) && tx.FeeAmount.Equal(money("3")) && tx.Pending
	})
}

// TestIngestSale tests that each installment is funded and left pending, and that the failure of any step stops before the next one.
func TestIngestSale(t *testing.T) {
	testSteps(t, func(_ *UseCase, m *mocks) []step {
		posts := func(matcher gomock.Matcher, id string) step {
			return func(err error) { m.midaz.EXPECT().PostTransaction(whatever, "org", "led", matcher).Return(id, err) }
		}

		return []step{
			func(err error) {
				m.connections.EXPECT().Find(whatever, "conn").Return(&domain.AcquirerConnection{ID: "conn", ReceivablesAccountID: "acc"}, err)
			},
			func(err error) { m.accounts.EXPECT().Find(whatever, "acc").Return(&merchantB, err) },
			func(err error) { m.sales.EXPECT().Save(whatever, whatever).Return(err) },
			posts(funding("FUND-SUMUP-NSU_1-1@conn"), "fund-1"),
			func(err error) { m.installments.EXPECT().UpdateFundingTxID(whatever, "inst_1", "fund-1").Return(err) },
			posts(receivable("REC-SUMUP-NSU_1-1@conn"), "rec-1"),
			func(err error) { m.installments.EXPECT().UpdateReceivableTxID(whatever, "inst_1", "rec-1").Return(err) },
			posts(funding("FUND-SUMUP-NSU_1-2@conn"), "fund-2"),
			func(err error) { m.installments.EXPECT().UpdateFundingTxID(whatever, "inst_2", "fund-2").Return(err) },
			posts(receivable("REC-SUMUP-NSU_1-2@conn"), "rec-2"),
			func(err error) { m.installments.EXPECT().UpdateReceivableTxID(whatever, "inst_2", "rec-2").Return(err) },
		}
	}, func(uc *UseCase) error { return uc.IngestSale(context.Background(), saleOf("NSU_1", 2)) })
}

// TestIngestSale_Reprocessed tests a manual sync or a re-delivered webhook. The database gives back the installments as they are stored:
// the first is fully booked, and the second was funded but its pending transaction failed. Only that one may be posted.
func TestIngestSale_Reprocessed(t *testing.T) {
	uc, m := newUseCase(t)
	m.saleOfMerchantB()
	m.sales.EXPECT().Save(whatever, whatever).DoAndReturn(func(_ context.Context, sale *domain.Sale) error {
		sale.Installments[0].MidazFundingTxID, sale.Installments[0].MidazReceivableTxID = ptr("fund-1"), ptr("rec-1")
		sale.Installments[1].MidazFundingTxID = ptr("fund-2")

		return nil
	})
	m.midaz.EXPECT().PostTransaction(whatever, "org", "led", receivable("REC-SUMUP-NSU_AGAIN-2@conn")).Return("rec-2", nil)
	m.installments.EXPECT().UpdateReceivableTxID(whatever, "inst_2", "rec-2")

	require.NoError(t, uc.IngestSale(context.Background(), saleOf("NSU_AGAIN", 2)))
}

// TestIngestSale_FullyBooked tests a sale from before the funding was recorded: only the receivable is known, and it is enough.
func TestIngestSale_FullyBooked(t *testing.T) {
	uc, m := newUseCase(t)
	m.saleOfMerchantB()
	m.sales.EXPECT().Save(whatever, whatever).DoAndReturn(func(_ context.Context, sale *domain.Sale) error {
		sale.Installments[0].MidazReceivableTxID = ptr("rec-done")
		return nil
	})

	require.NoError(t, uc.IngestSale(context.Background(), saleOf("NSU_DONE", 1)))
}

// TestIngestSale_Refusals tests sales with something missing.
func TestIngestSale_Refusals(t *testing.T) {
	uc, _ := newUseCase(t)

	assert.Equal(t, ErrEmptyConnectionID, uc.IngestSale(context.Background(), &domain.Sale{}))
	assert.Equal(t, ErrZeroGrossAmount, uc.IngestSale(context.Background(), &domain.Sale{ConnectionID: "conn"}))
	assert.Equal(t, ErrZeroInstallments, uc.IngestSale(context.Background(), &domain.Sale{ConnectionID: "conn", GrossAmount: money("100")}))
}

// TestIngestSale_FeeNotSentByTheAcquirer tests that the fee comes from the agreed rates, once.
func TestIngestSale_FeeNotSentByTheAcquirer(t *testing.T) {
	for name, tc := range map[string]struct {
		stored    *domain.Sale
		storedErr error
		method    string
		net       string
		want      error
	}{
		"estimated from the agreed rates":                   {nil, domain.ErrSaleNotFound, "DEBIT_CARD", "98.51", nil},
		"nothing is stored or booked with a made up fee":    {nil, domain.ErrSaleNotFound, "CREDIT_CARD", "", domain.ErrNoAgreedRate},
		"a stored sale keeps its fee when the rates change": {&domain.Sale{TotalMDRFee: money("2"), FeeEstimated: true}, nil, "DEBIT_CARD", "98", nil},
		"database down": {nil, errDown, "DEBIT_CARD", "", errDown},
	} {
		t.Run(name, func(t *testing.T) {
			uc, m := newUseCase(t)
			m.connections.EXPECT().Find(whatever, "conn").Return(&domain.AcquirerConnection{ID: "conn", ReceivablesAccountID: "acc", AgreedRates: testRates}, nil)
			m.accounts.EXPECT().Find(whatever, "acc").Return(&merchantB, nil)
			m.sales.EXPECT().FindByNSU(whatever, "conn", "1").Return(tc.stored, tc.storedErr)

			if tc.want == nil {
				m.sales.EXPECT().Save(whatever, whatever).DoAndReturn(func(_ context.Context, sale *domain.Sale) error {
					sale.Installments[0].MidazReceivableTxID = ptr("tx")
					return nil
				})
			}

			sale := oneInstallmentSale("1")
			sale.ConnectionID, sale.CardBrand, sale.PaymentMethod, sale.FeeMissing = "conn", "VISA", tc.method, true

			err := uc.IngestSale(context.Background(), &sale)
			require.ErrorIs(t, err, tc.want)

			if tc.want == nil {
				assert.True(t, sale.FeeEstimated)
				assert.Equal(t, tc.net, sale.TotalNetAmount.String())
				assert.Equal(t, tc.net, sale.Installments[0].NetAmount.String())
			}
		})
	}
}
