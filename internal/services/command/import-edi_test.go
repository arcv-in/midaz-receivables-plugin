package command

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

const (
	merchantDocument = "12345678000195"
	paddedNSU        = "000000000777"
)

// ediLine builds a fixed-width CV record of the EDI 3.2, of an installment of R$ 50 with a fee of R$ 1.50.
func ediLine(nsu, settlement string, n, count int) string {
	const gross, fee = 5000, 150

	return fmt.Sprintf("CV%-15s%-12s202603201430001%s11%011d%011d%011d%-19s%02d%02d%-12s%011d%011d%011d001001234000123456780%-12s001",
		merchantDocument, nsu, settlement, gross*count, fee*count, (gross-fee)*count, "411111******1111", n, count, nsu, gross, fee, gross-fee, "AUTH1")
}

func ediFile(lines ...string) *strings.Reader {
	return strings.NewReader("A00000002026032012000000" + "0042\n" + strings.Join(lines, "\n") + "\n")
}

// aditumConnection prepares an Aditum connection whose credentials have these properties.
func aditumConnection(t *testing.T, properties map[string]any) (*UseCase, *mocks) {
	t.Helper()

	uc, m := newUseCase(t)
	conn := connected(t, uc, domain.ConnectionCredentials{Token: "t", AdditionalProperties: properties})
	conn.AcquirerType = domain.AcquirerAditum
	m.connections.EXPECT().Find(whatever, "conn").Return(conn, nil).AnyTimes()

	return uc, m
}

func aditumRef(nsu string, number int) domain.ReceivableRef {
	return domain.ReceivableRef{Acquirer: domain.AcquirerAditum, NSU: nsu, InstallmentNumber: number}
}

// TestImportEdi_UnknownSale tests that a sale the plugin never saw is booked from the file, when the file has all of it.
func TestImportEdi_UnknownSale(t *testing.T) {
	uc, m := aditumConnection(t, nil)
	m.installments.EXPECT().Find(whatever, whatever).Return(nil, domain.ErrInstallmentNotFound).Times(4)

	var ingested []string
	m.books(&ingested)

	result, err := uc.ImportEdi(context.Background(), "conn", "ArquivoDoDia.txt", ediFile(
		ediLine(paddedNSU, "20260420", 1, 2),
		ediLine(paddedNSU, "20260520", 2, 2),
	))
	require.NoError(t, err)
	assert.Equal(t, "000042", result.MovementID)
	assert.Equal(t, "ArquivoDoDia.txt", result.FileName)
	assert.Equal(t, "2026-03-20", result.GenerationDate.Format(time.DateOnly))
	assert.Equal(t, 2, result.Records)
	assert.Equal(t, 1, result.Ingested)
	assert.Equal(t, []string{paddedNSU}, ingested)
}

// TestImportEdi_BookedSale tests that a booked installment follows the day of the file, and that a different amount is only reported.
// The NSU of the file is padded, and the charges of the acquirer came without the zeros.
func TestImportEdi_BookedSale(t *testing.T) {
	oldDay := time.Date(2026, 4, 18, 0, 0, 0, 0, time.UTC)
	booked := func(id string, number int, gross int64) *domain.Installment {
		return &domain.Installment{ID: id, ConnectionID: "conn", InstallmentNumber: number, GrossAmount: decimal.NewFromInt(gross),
			ExpectedSettlementDate: oldDay, Status: domain.InstallmentStatusPendingSettlement, MidazReceivableTxID: ptr("tx")}
	}

	uc, m := aditumConnection(t, nil)
	paid, elsewhere := booked("i3", 3, 50), booked("i4", 4, 50)
	paid.Status = domain.InstallmentStatusReconciled
	elsewhere.ConnectionID = "another"

	m.installments.EXPECT().Find(whatever, gomock.Cond(func(r domain.ReceivableRef) bool { return r.NSU == paddedNSU })).Return(nil, domain.ErrInstallmentNotFound).Times(5)
	m.installments.EXPECT().Find(whatever, aditumRef("777", 1)).Return(booked("i1", 1, 50), nil)
	m.installments.EXPECT().Find(whatever, aditumRef("777", 2)).Return(booked("i2", 2, 49), nil)
	m.installments.EXPECT().Find(whatever, aditumRef("777", 3)).Return(paid, nil)
	m.installments.EXPECT().Find(whatever, aditumRef("777", 4)).Return(elsewhere, nil)
	m.installments.EXPECT().Find(whatever, aditumRef("777", 5)).Return(nil, domain.ErrInstallmentNotFound)
	m.sales.EXPECT().FindByNSU(whatever, "conn", "777").Return(&domain.Sale{ID: "s1", ConnectionID: "conn", NSU: "777"}, nil)
	m.sales.EXPECT().Save(whatever, gomock.Cond(func(s *domain.Sale) bool {
		return len(s.Installments) == 1 && s.Installments[0].ID == "i1" && s.Installments[0].MidazReceivableTxID != nil &&
			s.Installments[0].ExpectedSettlementDate.Equal(time.Date(2026, 4, 20, 0, 0, 0, 0, time.UTC))
	}))

	var lines []string
	for n := 1; n <= 5; n++ {
		lines = append(lines, ediLine(paddedNSU, "20260420", n, 5))
	}

	result, err := uc.ImportEdi(context.Background(), "conn", "f.txt", ediFile(lines...))
	require.ErrorIs(t, err, ErrEdiHasErrors)
	assert.Equal(t, 1, result.Rescheduled)
	assert.Equal(t, 1, result.Unchanged)
	require.Len(t, result.Divergences, 1)
	assert.Equal(t, 2, result.Divergences[0].InstallmentNumber)
	assert.Equal(t, []EdiImportIssue{
		{paddedNSU, 4, "installment belongs to connection another"},
		{paddedNSU, 5, "installment missing from a sale that is already booked"},
	}, result.Errors)
}

// TestImportEdi_SameDay tests that importing the same file again changes nothing.
func TestImportEdi_SameDay(t *testing.T) {
	uc, m := aditumConnection(t, nil)
	m.installments.EXPECT().Find(whatever, aditumRef("777", 1)).Return(&domain.Installment{ConnectionID: "conn", InstallmentNumber: 1, GrossAmount: money("50"),
		ExpectedSettlementDate: time.Date(2026, 4, 20, 0, 0, 0, 0, time.UTC), Status: domain.InstallmentStatusPendingSettlement}, nil)

	result, err := uc.ImportEdi(context.Background(), "conn", "f.txt", ediFile(ediLine("777", "20260420", 1, 1)))
	require.NoError(t, err)
	assert.Equal(t, 1, result.Unchanged)
}

// TestImportEdi_PartialSale tests that half of an unknown sale is an error: the charges have to bring it first.
func TestImportEdi_PartialSale(t *testing.T) {
	uc, m := aditumConnection(t, nil)
	m.installments.EXPECT().Find(whatever, whatever).Return(nil, domain.ErrInstallmentNotFound).Times(2)

	result, err := uc.ImportEdi(context.Background(), "conn", "f.txt", ediFile(
		ediLine("000000000888", "20260520", 2, 3),
		ediLine("", "20260520", 1, 1), // without NSU nobody can tell which sale it is
	))
	require.ErrorIs(t, err, ErrEdiHasErrors)
	require.Len(t, result.Errors, 2)
	assert.Contains(t, result.Errors[0].Message, "has no transaction NSU")
	assert.Contains(t, result.Errors[1].Message, "1 of 3 installments")
}

// TestImportEdi_Refusals tests files that are not for the connection, and connections that take no file.
func TestImportEdi_Refusals(t *testing.T) {
	uc, m := aditumConnection(t, map[string]any{"merchant_credential": "99.999.999/0001-99"})
	aFile := func() *strings.Reader { return ediFile(ediLine(paddedNSU, "20260420", 1, 1)) }

	_, err := uc.ImportEdi(context.Background(), "conn", "f.txt", aFile())
	require.ErrorIs(t, err, ErrEdiMerchantMismatch)

	_, err = uc.ImportEdi(context.Background(), "conn", "f.txt", strings.NewReader("hello\nworld\n"))
	require.ErrorIs(t, err, ErrEdiInvalidFile)

	_, err = uc.ImportEdi(context.Background(), "conn", "f.txt", strings.NewReader(strings.Repeat("x", 1<<20)))
	require.ErrorContains(t, err, "too long")

	uc.Encryptor = brokenEncryptor{}
	_, err = uc.ImportEdi(context.Background(), "conn", "f.txt", aFile())
	require.ErrorIs(t, err, errDown)

	for want, conn := range map[error]*domain.AcquirerConnection{
		ErrEdiNotAditumConnection: {AcquirerType: domain.AcquirerSumUp, Status: domain.ConnectionStatusActive},
		ErrConnectionInactive:     {AcquirerType: domain.AcquirerAditum, Status: domain.ConnectionStatusInactive},
		errDown:                   nil,
	} {
		var findErr error
		if conn == nil {
			findErr = errDown
		}

		m.connections.EXPECT().Find(whatever, "other").Return(conn, findErr)

		_, err = uc.ImportEdi(context.Background(), "other", "f.txt", aFile())
		require.ErrorIs(t, err, want)
	}
}

// TestImportEdi_OwnFile tests a file of the merchant the credentials declare, written in another way.
func TestImportEdi_OwnFile(t *testing.T) {
	uc, m := aditumConnection(t, map[string]any{"cnpj": "12.345.678/0001-95"})
	m.installments.EXPECT().Find(whatever, whatever).Return(nil, domain.ErrInstallmentNotFound).AnyTimes()

	var ingested []string
	m.books(&ingested)

	_, err := uc.ImportEdi(context.Background(), "conn", "f.txt", ediFile(ediLine(paddedNSU, "20260420", 1, 1)))
	require.NoError(t, err)
	assert.Len(t, ingested, 1)
}

// TestImportEdi_Failures tests that a failure is reported with the sale it happened in.
func TestImportEdi_Failures(t *testing.T) {
	booked := &domain.Installment{ConnectionID: "conn", InstallmentNumber: 1, GrossAmount: money("50"), Status: domain.InstallmentStatusOverdue}

	for name, expect := range map[string]func(*mocks){
		"looking up installment 1": func(m *mocks) { m.installments.EXPECT().Find(whatever, whatever).Return(nil, errDown) },
		"failed booking sale from EDI": func(m *mocks) {
			m.installments.EXPECT().Find(whatever, whatever).Return(nil, domain.ErrInstallmentNotFound)
			m.accounts.EXPECT().Find(whatever, "acc").Return(nil, errDown)
		},
		"failed loading booked sale": func(m *mocks) {
			m.installments.EXPECT().Find(whatever, whatever).Return(booked, nil)
			m.sales.EXPECT().FindByNSU(whatever, "conn", "777").Return(nil, errDown)
		},
		"failed updating settlement dates": func(m *mocks) {
			m.installments.EXPECT().Find(whatever, whatever).Return(booked, nil)
			m.sales.EXPECT().FindByNSU(whatever, "conn", "777").Return(&domain.Sale{}, nil)
			m.sales.EXPECT().Save(whatever, whatever).Return(errDown)
		},
	} {
		t.Run(name, func(t *testing.T) {
			uc, m := aditumConnection(t, nil)
			expect(m)

			result, err := uc.ImportEdi(context.Background(), "conn", "f.txt", ediFile(ediLine("777", "20260420", 1, 1)))
			require.ErrorIs(t, err, ErrEdiHasErrors)
			assert.Contains(t, result.Errors[0].Message, name)
			assert.Contains(t, result.Errors[0].Message, errDown.Error())
		})
	}
}

// TestImportEdi_Stopped tests that an import that is stopped does not count as one with errors: the file is tried again later.
func TestImportEdi_Stopped(t *testing.T) {
	uc, _ := aditumConnection(t, nil)

	ctx, stop := context.WithCancel(context.Background())
	stop()

	result, err := uc.ImportEdi(ctx, "conn", "f.txt", ediFile(ediLine("777", "20260420", 1, 1)))
	require.ErrorIs(t, err, context.Canceled)
	assert.False(t, errors.Is(err, ErrEdiHasErrors))
	assert.Equal(t, 1, result.Sales)
}
