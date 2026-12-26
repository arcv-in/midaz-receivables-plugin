package command

import (
	"context"
	"strings"
	"testing"

	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	companyA = "aaaaaaaa-0000-4000-8000-000000000001"
	companyB = "bbbbbbbb-0000-4000-8000-000000000001"
	motherID = "aaaaaaaa-0000-4000-8000-00000000000a"
)

func midazAccount(id, alias, company, role string) *domain.MidazAccount {
	return &domain.MidazAccount{ID: id, Alias: alias, Metadata: map[string]any{domain.MetadataCompanyID: company, domain.MetadataRole: role}}
}

// finds registers what Midaz answers for each lookup, and nothing for the others.
func (m *mocks) finds(accounts map[string]*domain.MidazAccount) {
	m.midaz.EXPECT().FindAccount(whatever, "org", "led", whatever).AnyTimes().
		DoAndReturn(func(_ context.Context, _, _, ref string) (*domain.MidazAccount, error) { return accounts[ref], nil })
}

// TestCreateAccount_ForAService tests the subaccounts, and that the failure of any step stores no account.
func TestCreateAccount_ForAService(t *testing.T) {
	parentID, receivablesID := "mother-id", "receivables-id"

	testSteps(t, func(_ *UseCase, m *mocks) []step {
		return []step{
			func(err error) {
				m.midaz.EXPECT().CreateAccount(whatever, "org_1", "led_1", "@merchant_a_receivables", "Merchant Alpha", "creditCard", &parentID, "").
					Return(receivablesID, err)
			},
			func(err error) {
				m.midaz.EXPECT().CreateAccount(whatever, "org_1", "led_1", "@merchant_a_receivables_mdr", "Merchant Alpha - MDR Revenue", "revenue", &receivablesID, "").
					Return("mdr-id", err)
			},
			func(err error) {
				m.midaz.EXPECT().CreateAccount(whatever, "org_1", "led_1", "@merchant_a_receivables_fees", "Merchant Alpha - Tariffs & Deductions", "deposit", &receivablesID, "").
					Return("fees-id", err)
			},
			func(err error) {
				m.accounts.EXPECT().Create(whatever, &domain.ReceivablesAccount{
					OrganizationID: "org_1", LedgerID: "led_1", MidazAccountID: receivablesID, ParentAccountID: &parentID, MotherAccountAlias: "@merchant_a",
					AccountAlias: "@merchant_a_receivables", MDRRevenueAccountAlias: "@merchant_a_receivables_mdr", FeeAccountAlias: "@merchant_a_receivables_fees",
					CheckingAccountAlias: "@merchant_a_of_sicredi", Name: "Merchant Alpha", Status: "ACTIVE",
				}).Return(err)
			},
		}
	}, func(uc *UseCase) error {
		account, err := uc.CreateAccount(context.Background(), CreateAccountInput{
			OrganizationID: "org_1", LedgerID: "led_1", ParentAccountID: &parentID, MotherAccountAlias: "@merchant_a",
			Alias: "merchant_a", Name: "Merchant Alpha", DefaultCheckingAccountAlias: "merchant_a/of_sicredi",
		})
		assert.Equal(t, err != nil, account == nil)

		return err
	})
}

// TestCreateAccount_Refusals tests names Midaz would not take.
func TestCreateAccount_Refusals(t *testing.T) {
	uc, _ := newUseCase(t)

	for _, tc := range []struct {
		input CreateAccountInput
		want  error
	}{
		{CreateAccountInput{}, ErrEmptyAccountAlias},
		{CreateAccountInput{Alias: "valid"}, ErrEmptyAccountName},
		{CreateAccountInput{Alias: "bad alias!", Name: "X"}, domain.ErrInvalidAliasBase},
		{CreateAccountInput{Alias: strings.Repeat("a", 90), Name: "X"}, domain.ErrAliasTooLong},
	} {
		_, err := uc.CreateAccount(context.Background(), tc.input)
		assert.ErrorIs(t, err, tc.want)
	}
}

// TestCreateAccount_ForACompany tests that a company only uses accounts of its own, in the ledger of the service.
func TestCreateAccount_ForACompany(t *testing.T) {
	input := CreateAccountInput{
		CompanyID: companyA, OrganizationID: "another", LedgerID: "another", Alias: "loja", Name: "Loja",
		MotherAccountAlias: "@mae", DefaultCheckingAccountAlias: "@mae_of_sicredi",
	}

	t.Run("uses its own accounts and records the company", func(t *testing.T) {
		uc, m := newUseCase(t)
		m.finds(map[string]*domain.MidazAccount{
			"@mae":                   midazAccount(motherID, "@mae", companyA, domain.RoleMotherAccount),
			"@mae_of_sicredi":        midazAccount("of", "@mae_of_sicredi", companyA, ""),
			"@loja_receivables":      midazAccount("rec", "@loja_receivables", companyA, ""),
			"@loja_receivables_mdr":  midazAccount("mdr", "@loja_receivables_mdr", companyA, ""),
			"@loja_receivables_fees": midazAccount("fee", "@loja_receivables_fees", companyA, ""),
		})
		m.midaz.EXPECT().CreateAccount(whatever, "org", "led", whatever, whatever, whatever, whatever, companyA).Return("rec", nil).Times(3)
		m.accounts.EXPECT().Create(whatever, whatever)

		account, err := uc.CreateAccount(context.Background(), input)
		require.NoError(t, err)
		assert.Equal(t, companyA, account.CompanyID)
		assert.Equal(t, motherID, *account.ParentAccountID)
		assert.Equal(t, "@mae", account.MotherAccountAlias)
	})

	mother := midazAccount(motherID, "@mae", companyA, domain.RoleMotherAccount)

	for name, tc := range map[string]struct {
		change   func(*CreateAccountInput)
		accounts map[string]*domain.MidazAccount
		want     error
	}{
		"no mother account":             {func(in *CreateAccountInput) { in.MotherAccountAlias = "" }, nil, ErrMotherAccountRequired},
		"mother account does not exist": {nil, nil, ErrAccountNotFromCompany},
		"mother account that is not an id": {
			func(in *CreateAccountInput) { in.ParentAccountID = ptr("../accounts") }, map[string]*domain.MidazAccount{"@mae": mother}, ErrAccountNotFromCompany,
		},
		"mother account of another company": {
			nil, map[string]*domain.MidazAccount{"@mae": midazAccount(motherID, "@mae", companyB, domain.RoleMotherAccount)}, ErrAccountNotFromCompany,
		},
		"the id wins over an alias of its own": {
			func(in *CreateAccountInput) { in.ParentAccountID = ptr(motherID) },
			map[string]*domain.MidazAccount{
				"@mae":   midazAccount("x", "@mae", companyA, domain.RoleMotherAccount),
				motherID: midazAccount(motherID, "@outra", companyB, domain.RoleMotherAccount),
			}, ErrAccountNotFromCompany,
		},
		"own account that is not a mother account": {
			nil, map[string]*domain.MidazAccount{"@mae": midazAccount(motherID, "@mae", companyA, "")}, ErrAccountNotFromCompany,
		},
		"checking account of another company": {
			nil, map[string]*domain.MidazAccount{"@mae": mother, "@mae_of_sicredi": midazAccount("of", "@mae_of_sicredi", companyB, "")}, ErrAccountNotFromCompany,
		},
	} {
		t.Run(name, func(t *testing.T) {
			uc, m := newUseCase(t)
			m.finds(tc.accounts)

			in := input
			if tc.change != nil {
				tc.change(&in)
			}

			_, err := uc.CreateAccount(context.Background(), in)
			require.ErrorIs(t, err, tc.want)
		})
	}

	t.Run("does not take over an existing alias of another company", func(t *testing.T) {
		uc, m := newUseCase(t)
		m.finds(map[string]*domain.MidazAccount{
			"@mae":              mother,
			"@mae_of_sicredi":   midazAccount("of", "@mae_of_sicredi", companyA, ""),
			"@loja_receivables": midazAccount("rec-b", "@loja_receivables", companyB, ""),
		})
		m.midaz.EXPECT().CreateAccount(whatever, "org", "led", "@loja_receivables", whatever, whatever, whatever, companyA).Return("rec-b", nil)

		_, err := uc.CreateAccount(context.Background(), input)
		require.ErrorIs(t, err, ErrAliasTaken)
	})

	t.Run("Midaz down", func(t *testing.T) {
		uc, m := newUseCase(t)
		m.midaz.EXPECT().FindAccount(whatever, "org", "led", "@mae").Return(nil, errDown)

		_, err := uc.CreateAccount(context.Background(), input)
		require.ErrorIs(t, err, errDown)

		m.midaz.EXPECT().FindAccount(whatever, "org", "led", "@mae").Return(mother, nil)
		m.midaz.EXPECT().FindAccount(whatever, "org", "led", "@mae_of_sicredi").Return(nil, errDown)

		_, err = uc.CreateAccount(context.Background(), input)
		require.ErrorIs(t, err, errDown)
	})
}
