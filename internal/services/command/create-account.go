package command

import (
	"context"
	"fmt"
	"strings"

	libCommons "github.com/LerianStudio/lib-commons/v2/commons"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
	"github.com/google/uuid"
)

var (
	// ErrEmptyAccountAlias is returned when the account has no alias.
	ErrEmptyAccountAlias = &domain.Error{Kind: domain.KindUnprocessable, Message: "create_receivables_account: alias is required"}
	// ErrEmptyAccountName is returned when the account has no name.
	ErrEmptyAccountName = &domain.Error{Kind: domain.KindUnprocessable, Message: "create_receivables_account: name is required"}
	// ErrMotherAccountRequired, ErrAccountNotFromCompany and ErrAliasTaken only apply to requests
	// made for a company. They never tell whether the account exists for someone else.
	ErrMotherAccountRequired = &domain.Error{Kind: domain.KindUnprocessable,
		Message: "create_receivables_account: parentAccountId or motherAccountAlias is required"}
	ErrAccountNotFromCompany = &domain.Error{Kind: domain.KindUnprocessable, Message: "create_receivables_account: account not found in this company"}
	ErrAliasTaken            = &domain.Error{Kind: domain.KindUnprocessable, Message: "create_receivables_account: alias is not available"}
)

// CreateAccountInput is a receivables account to be opened under the account a merchant already has in Midaz.
type CreateAccountInput struct {
	CompanyID                   string  `json:"-"`                            // set from the authenticated request, never from the body
	OrganizationID              string  `json:"organizationId"`               // ignored for a company; empty is the one of the service
	LedgerID                    string  `json:"ledgerId"`                     // ignored for a company; empty is the one of the service
	ParentAccountID             *string `json:"parentAccountId,omitempty"`    // Mother Account ID in Midaz (CNPJ Master)
	MotherAccountAlias          string  `json:"motherAccountAlias,omitempty"` // e.g. "@merchant_alpha"
	Alias                       string  `json:"alias"`                        // stable client identifier, e.g. "merchant_alpha" -> "@merchant_alpha_receivables"
	Name                        string  `json:"name"`
	DefaultCheckingAccountAlias string  `json:"defaultCheckingAccountAlias"`
}

// CreateAccount provisions a receivables account in Midaz, with one subaccount for the fees of the sales and another for the
// tariffs, and stores it.
func (uc *UseCase) CreateAccount(ctx context.Context, input CreateAccountInput) (*domain.ReceivablesAccount, error) {
	_, tracer, _, _ := libCommons.NewTrackingFromContext(ctx)

	ctx, span := tracer.Start(ctx, "command.create_account")
	defer span.End()

	if strings.TrimSpace(input.Alias) == "" {
		return nil, ErrEmptyAccountAlias
	}

	if strings.TrimSpace(input.Name) == "" {
		return nil, ErrEmptyAccountName
	}

	base, err := domain.NormalizeAliasBase(input.Alias)
	if err != nil {
		return nil, fmt.Errorf("create_receivables_account: %w", err)
	}

	alias, mdrAlias, feeAlias, err := domain.ReceivablesAccountAliases(base)
	if err != nil {
		return nil, fmt.Errorf("create_receivables_account: %w", err)
	}

	// Callers acting for a company never choose the ledger, only internal services do.
	if input.OrganizationID == "" || input.CompanyID != "" {
		input.OrganizationID = uc.Options.OrganizationID
	}

	if input.LedgerID == "" || input.CompanyID != "" {
		input.LedgerID = uc.Options.LedgerID
	}

	input.DefaultCheckingAccountAlias = domain.NormalizeAccountAlias(input.DefaultCheckingAccountAlias)
	input.MotherAccountAlias = domain.NormalizeAccountAlias(input.MotherAccountAlias)

	if input.CompanyID != "" {
		mother, err := uc.companyMotherAccount(ctx, input)
		if err != nil {
			return nil, err
		}

		input.ParentAccountID, input.MotherAccountAlias = &mother.ID, mother.Alias

		if input.DefaultCheckingAccountAlias != "" {
			if err := uc.requireOwned(ctx, input, input.DefaultCheckingAccountAlias, ErrAccountNotFromCompany); err != nil {
				return nil, err
			}
		}
	}

	midazAccountID, err := uc.provision(ctx, input, alias, input.Name, "creditCard", input.ParentAccountID)
	if err != nil {
		return nil, fmt.Errorf("create_receivables_account: failed to provision receivables account in Midaz: %w", err)
	}

	// The subaccounts go under the receivables account, or under the mother account when Midaz did not say the id of the first.
	parentID := input.ParentAccountID
	if midazAccountID != "" && midazAccountID != alias {
		parentID = &midazAccountID
	}

	if _, err := uc.provision(ctx, input, mdrAlias, input.Name+" - MDR Revenue", "revenue", parentID); err != nil {
		return nil, fmt.Errorf("create_receivables_account: failed to provision MDR revenue subaccount %s in Midaz: %w", mdrAlias, err)
	}

	if _, err := uc.provision(ctx, input, feeAlias, input.Name+" - Tariffs & Deductions", "deposit", parentID); err != nil {
		return nil, fmt.Errorf("create_receivables_account: failed to provision fees subaccount %s in Midaz: %w", feeAlias, err)
	}

	account := &domain.ReceivablesAccount{
		CompanyID:              input.CompanyID,
		OrganizationID:         input.OrganizationID,
		LedgerID:               input.LedgerID,
		MidazAccountID:         midazAccountID,
		ParentAccountID:        input.ParentAccountID,
		MotherAccountAlias:     input.MotherAccountAlias,
		AccountAlias:           alias,
		MDRRevenueAccountAlias: mdrAlias,
		FeeAccountAlias:        feeAlias,
		CheckingAccountAlias:   input.DefaultCheckingAccountAlias,
		Name:                   input.Name,
		Status:                 "ACTIVE",
	}

	if err := uc.AccountRepo.Create(ctx, account); err != nil {
		return nil, fmt.Errorf("create_receivables_account: failed to persist in repository: %w", err)
	}

	return account, nil
}

// provision creates a Midaz account. The alias is chosen by the user and Midaz answers with the
// existing account when it is taken, so for a company the result is only accepted if it is its own.
func (uc *UseCase) provision(ctx context.Context, input CreateAccountInput, alias, name, accountType string, parentID *string) (string, error) {
	id, err := uc.MidazRepo.CreateAccount(ctx, input.OrganizationID, input.LedgerID, alias, name, accountType, parentID, input.CompanyID)
	if err != nil {
		return "", err
	}

	if input.CompanyID != "" {
		if err := uc.requireOwned(ctx, input, alias, ErrAliasTaken); err != nil {
			return "", err
		}
	}

	return id, nil
}

// companyMotherAccount resolves the mother account of the request and checks it is the company's.
func (uc *UseCase) companyMotherAccount(ctx context.Context, input CreateAccountInput) (*domain.MidazAccount, error) {
	ref := input.MotherAccountAlias

	if input.ParentAccountID != nil && *input.ParentAccountID != "" {
		if _, err := uuid.Parse(*input.ParentAccountID); err != nil {
			return nil, fmt.Errorf("mother account: %w", ErrAccountNotFromCompany)
		}

		ref = *input.ParentAccountID
	}

	if ref == "" {
		return nil, ErrMotherAccountRequired
	}

	account, err := uc.MidazRepo.FindAccount(ctx, input.OrganizationID, input.LedgerID, ref)
	if err != nil {
		return nil, fmt.Errorf("create_receivables_account: failed looking up mother account: %w", err)
	}

	if !account.OwnedBy(input.CompanyID) || account.Metadata[domain.MetadataRole] != domain.RoleMotherAccount {
		return nil, fmt.Errorf("mother account: %w", ErrAccountNotFromCompany)
	}

	return account, nil
}

func (uc *UseCase) requireOwned(ctx context.Context, input CreateAccountInput, alias string, notOwned error) error {
	account, err := uc.MidazRepo.FindAccount(ctx, input.OrganizationID, input.LedgerID, alias)
	if err != nil {
		return fmt.Errorf("create_receivables_account: failed looking up %s: %w", alias, err)
	}

	if !account.OwnedBy(input.CompanyID) {
		return fmt.Errorf("%s: %w", alias, notOwned)
	}

	return nil
}
