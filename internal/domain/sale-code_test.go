package domain

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReceivableCode_RoundTrip(t *testing.T) {
	const conn = "5f0c2c1e-7b0d-4b7c-9a3e-2d1f0a9b8c7d"
	for _, nsu := range []string{"987654321", "CHAR_67FC568B-00D8-431D-B2E7-755E3E6C66A1", "a@b"} {
		inst := Installment{ConnectionID: conn, Acquirer: AcquirerPagBank, NSU: nsu, InstallmentNumber: 12}
		ref, err := ParseDeterministicReceivableCode(inst.DeterministicReceivableCode())
		require.NoError(t, err)
		assert.Equal(t, ReceivableRef{ConnectionID: conn, Acquirer: AcquirerPagBank, NSU: nsu, InstallmentNumber: 12}, ref)
		assert.LessOrEqual(t, len(inst.DeterministicCode("UNFUND")), 100, "Midaz limits transaction codes to 100 characters")
	}
}

func TestReceivableCode_WithoutConnection(t *testing.T) {
	ref, err := ParseDeterministicReceivableCode("REC-SUMUP-NSU-1-2")
	require.NoError(t, err)
	assert.Equal(t, ReceivableRef{Acquirer: AcquirerSumUp, NSU: "NSU-1", InstallmentNumber: 2}, ref)
}

func TestReceivableCode_DiffersBetweenConnections(t *testing.T) {
	a := Installment{ConnectionID: "aaaaaaaa-0000-4000-8000-000000000001", Acquirer: AcquirerSumUp, NSU: "1", InstallmentNumber: 1}
	b := a
	b.ConnectionID = "bbbbbbbb-0000-4000-8000-000000000001"
	assert.NotEqual(t, MidazIdempotencyKey(a.DeterministicFundingCode()), MidazIdempotencyKey(b.DeterministicFundingCode()))
}
