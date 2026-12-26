package domain

import (
	"testing"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
)

func TestValidateAgreedRates(t *testing.T) {
	rate := func(brand, method string, from, to int, value string) AgreedRate {
		return AgreedRate{CardBrand: brand, PaymentMethod: method, InstallmentsFrom: from, InstallmentsTo: to, Rate: decimal.RequireFromString(value)}
	}

	assert.ErrorIs(t, ValidateAgreedRates(nil), ErrNoAgreedRates)
	assert.NoError(t, ValidateAgreedRates([]AgreedRate{
		rate("visa", "DEBIT_CARD", 1, 1, "1.49"), rate("visa", "CREDIT_CARD", 1, 1, "2.89"),
		rate("visa", "CREDIT_CARD", 2, 6, "4.59"), rate("elo", "CREDIT_CARD", 2, 6, "4.59"), rate("", "PIX", 1, 1, "0"),
	}))

	for name, rates := range map[string][]AgreedRate{
		"card without brand":  {rate("", "CREDIT_CARD", 1, 1, "1")},
		"pix with brand":      {rate("visa", "PIX", 1, 1, "1")},
		"unknown method":      {rate("visa", "CARD", 1, 1, "1")},
		"zero installments":   {rate("visa", "CREDIT_CARD", 0, 1, "1")},
		"inverted range":      {rate("visa", "CREDIT_CARD", 6, 2, "1")},
		"range too long":      {rate("visa", "CREDIT_CARD", 1, 100, "1")},
		"negative rate":       {rate("visa", "CREDIT_CARD", 1, 1, "-1")},
		"rate of 100 percent": {rate("visa", "CREDIT_CARD", 1, 1, "100")},
		"overlapping ranges":  {rate("visa", "CREDIT_CARD", 2, 6, "1"), rate("VISA", "CREDIT_CARD", 6, 12, "2")},
		"same brand renamed":  {rate("amex", "CREDIT_CARD", 1, 1, "1"), rate("AMERICAN_EXPRESS", "CREDIT_CARD", 1, 1, "2")},
		"too many":            make([]AgreedRate, maxAgreedRates+1),
	} {
		assert.ErrorIs(t, ValidateAgreedRates(rates), ErrInvalidAgreedRates, name)
	}
}

func TestEstimateFee(t *testing.T) {
	d := decimal.RequireFromString
	rates := []AgreedRate{
		{CardBrand: "visa", PaymentMethod: "DEBIT_CARD", InstallmentsFrom: 1, InstallmentsTo: 1, Rate: d("1.49")},
		{CardBrand: "amex", PaymentMethod: "CREDIT_CARD", InstallmentsFrom: 2, InstallmentsTo: 6, Rate: d("4.59")},
		{PaymentMethod: "PIX", InstallmentsFrom: 1, InstallmentsTo: 1, Rate: d("0")},
	}
	for name, tc := range map[string]struct {
		brand, method string
		count         int
		want          string // empty: not covered
	}{
		"debit":                   {"VISA", "DEBIT_CARD", 1, "1.49"},
		"brand written otherwise": {"AMERICAN_EXPRESS", "CREDIT_CARD", 6, "4.59"},
		"unknown card kind in installments is credit": {"amex", "CARD", 3, "4.59"},
		"pix ignores the brand":                       {"x", "PIX", 1, "0"},
		"range not covered":                           {"amex", "CREDIT_CARD", 7, ""},
		"brand not covered":                           {"ELO", "DEBIT_CARD", 1, ""},
		"unknown card kind paid at once":              {"VISA", "CARD", 1, ""},
	} {
		fee, err := EstimateFee(rates, &Sale{CardBrand: tc.brand, PaymentMethod: tc.method, InstallmentsCount: tc.count, GrossAmount: d("100")})
		if tc.want == "" {
			assert.ErrorIs(t, err, ErrNoAgreedRate, name)
			continue
		}
		assert.NoError(t, err, name)
		assert.Equal(t, tc.want, fee.String(), name)
	}
}

func TestSale_SetFee(t *testing.T) {
	d := decimal.RequireFromString
	sale := Sale{GrossAmount: d("100"), Installments: []Installment{{GrossAmount: d("33.34")}, {GrossAmount: d("33.33")}, {GrossAmount: d("33.33")}}}
	sale.SetFee(d("4.60"))

	fees, nets := decimal.Zero, decimal.Zero
	for _, i := range sale.Installments {
		fees, nets = fees.Add(i.MDRFee), nets.Add(i.NetAmount)
		assert.True(t, i.GrossAmount.Sub(i.MDRFee).Equal(i.NetAmount))
	}
	assert.Equal(t, "4.6", fees.String())
	assert.Equal(t, "95.4", nets.String())
	assert.Equal(t, "95.4", sale.TotalNetAmount.String())
}
