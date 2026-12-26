//go:build integration

package midaz

// Client tests: run the plugin's real client (internal/adapters/http/out/midaz)
// against the real Midaz. They describe the EXPECTED behaviour in the new
// pattern (single @external/BRL, "_" in aliases). A failure here is a bug in
// the client (or a domain alias still using "/"), not in the test.

import (
	"context"
	"net/http"
	"testing"

	out "github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/http/out/midaz"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

func newClient() *out.Client {
	options := out.Options{
		OnboardingURL:  onboardingURL(),
		TransactionURL: transactionURL(),
	}
	return out.NewClient(options, nil)
}

func TestClient_CheckAccountExists(t *testing.T) {
	l := NewLedger(t)
	c := newClient()
	ctx := context.Background()

	alias := uniq("@receivables")
	l.MustAccount(t, alias, "deposit", "")

	ok, err := c.CheckAccountExists(ctx, l.OrgID, l.LedgerID, alias)
	if err != nil || !ok {
		t.Fatalf("existing alias: want true,nil got %v,%v", ok, err)
	}

	ok, err = c.CheckAccountExists(ctx, l.OrgID, l.LedgerID, "@does_not_exist")
	if err != nil {
		t.Fatalf("missing alias: unexpected error %v", err)
	}
	if ok {
		t.Fatalf("missing alias reported as existing (GET /accounts?alias= ignores the filter; use /accounts/alias/{alias})")
	}
}

func TestClient_CreateAccountAndSubAccount(t *testing.T) {
	l := NewLedger(t)
	c := newClient()
	ctx := context.Background()

	parentAlias := uniq("@receivables")
	parentID, err := c.CreateAccount(ctx, l.OrgID, l.LedgerID, parentAlias, "Receivables", "deposit", nil, "")
	if err != nil {
		t.Fatalf("create parent: %v", err)
	}
	if _, err := uuid.Parse(parentID); err != nil {
		t.Fatalf("CreateAccount should return the Midaz account id, got %q", parentID)
	}

	childAlias := uniq("@receivables_sumup")
	childID, err := c.CreateAccount(ctx, l.OrgID, l.LedgerID, childAlias, "Receivables SumUp", "deposit", &parentID, "")
	if err != nil {
		t.Fatalf("create sub-account: %v", err)
	}
	got := l.AccountByAlias(t, childAlias)
	if got.Status != http.StatusOK || got.JSON(t)["parentAccountId"] != parentID || got.JSON(t)["id"] != childID {
		t.Fatalf("sub-account not linked to parent: %s", got)
	}

	t.Run("creating again is not an error", func(t *testing.T) {
		if _, err := c.CreateAccount(ctx, l.OrgID, l.LedgerID, childAlias, "again", "deposit", &parentID, ""); err != nil {
			t.Fatalf("duplicate create: %v", err)
		}
	})
}

func TestClient_CheckAccountExistsFindsExternalBRL(t *testing.T) {
	// @external/BRL is not addressable by /accounts/alias/{alias}; the client must use
	// /accounts/external/BRL for it.
	l := NewLedger(t)
	ok, err := newClient().CheckAccountExists(context.Background(), l.OrgID, l.LedgerID, domain.ExternalBRLAccountAlias)
	if err != nil || !ok {
		t.Fatalf("%s: want true,nil got %v,%v", domain.ExternalBRLAccountAlias, ok, err)
	}
}

func TestClient_EnsureAcquirerInternalAccount(t *testing.T) {
	l := NewLedger(t)
	c := newClient()
	alias, err := c.EnsureAcquirerInternalAccount(context.Background(), l.OrgID, l.LedgerID, domain.AcquirerSumUp)
	if err != nil {
		t.Fatalf("EnsureAcquirerInternalAccount(SUMUP): %v", err)
	}
	if r := l.AccountByAlias(t, alias); r.Status != http.StatusOK {
		t.Fatalf("returned alias %q does not exist in Midaz: %s", alias, r)
	}
}

func TestClient_PostTransactionFromExternalBRL(t *testing.T) {
	l := NewLedger(t)
	c := newClient()
	acc := uniq("@receivables_sumup")
	l.MustAccount(t, acc, "deposit", "")

	id, err := c.PostTransaction(context.Background(), l.OrgID, l.LedgerID, &domain.MidazTransactionPayload{
		Description:             "sale ingestion",
		Code:                    "SALE-" + uuid.NewString(),
		Amount:                  decimal.RequireFromString("100.00"),
		AssetCode:               "BRL",
		SourceAccountAlias:      ExternalBRL,
		DestinationAccountAlias: acc,
		Metadata:                map[string]any{"nsu": "123"},
	})
	if err != nil {
		t.Fatalf("PostTransaction: %v", err)
	}
	if _, err := uuid.Parse(id); err != nil {
		t.Fatalf("PostTransaction should return the Midaz transaction id, got %q", id)
	}
	l.AssertBalance(t, acc, "100", "0")
}

func TestClient_PendingAndCommit(t *testing.T) {
	l := NewLedger(t)
	c := newClient()
	ctx := context.Background()
	src := uniq("@receivables_sumup")
	dst := uniq("@bank_itau")
	fee := uniq("@fees_sumup")
	l.MustAccount(t, src, "deposit", "")
	l.MustAccount(t, dst, "deposit", "")
	l.MustAccount(t, fee, "deposit", "")
	l.Fund(t, src, "100.00")

	id, err := c.PostTransaction(ctx, l.OrgID, l.LedgerID, &domain.MidazTransactionPayload{
		ChartOfAccountsGroupName: "ACQUIRER_RECEIVABLES",
		Description:              "settlement",
		Code:                     "SET-" + uuid.NewString(),
		Amount:                   decimal.RequireFromString("50.00"),
		SourceAccountAlias:       src,
		DestinationAccountAlias:  dst,
		FeeAmount:                decimal.RequireFromString("1.50"),
		FeeAccountAlias:          fee,
		Pending:                  true,
	})
	if err != nil {
		t.Fatalf("pending PostTransaction: %v", err)
	}
	l.AssertBalance(t, src, "50", "50")

	if err := c.CommitTransaction(ctx, l.OrgID, l.LedgerID, id); err != nil {
		t.Fatalf("CommitTransaction: %v", err)
	}
	l.AssertBalance(t, src, "50", "0")
	l.AssertBalance(t, dst, "48.5", "0")
	l.AssertBalance(t, fee, "1.5", "0")

	t.Run("commit retry is idempotent", func(t *testing.T) {
		if err := c.CommitTransaction(ctx, l.OrgID, l.LedgerID, id); err != nil {
			t.Fatalf("second CommitTransaction should be a no-op, got: %v", err)
		}
	})
}

func TestClient_PostTransactionRetryDoesNotDoublePost(t *testing.T) {
	l := NewLedger(t)
	c := newClient()
	acc := uniq("@receivables_sumup")
	l.MustAccount(t, acc, "deposit", "")

	p := &domain.MidazTransactionPayload{
		Description:             "sale ingestion",
		Code:                    "SALE-" + uuid.NewString(),
		Amount:                  decimal.RequireFromString("10.00"),
		SourceAccountAlias:      ExternalBRL,
		DestinationAccountAlias: acc,
		Metadata:                map[string]any{"sale_id": "S-1"},
	}
	for i := 0; i < 2; i++ {
		if _, err := c.PostTransaction(context.Background(), l.OrgID, l.LedgerID, p); err != nil {
			t.Fatalf("post #%d: %v", i+1, err)
		}
	}
	l.AssertBalance(t, acc, "10", "0")

	t.Run("two different sales with the same amount are both posted", func(t *testing.T) {
		p2 := *p
		p2.Code = "SALE-" + uuid.NewString()
		p2.Metadata = map[string]any{"sale_id": "S-2"}
		if _, err := c.PostTransaction(context.Background(), l.OrgID, l.LedgerID, &p2); err != nil {
			t.Fatalf("second sale: %v", err)
		}
		l.AssertBalance(t, acc, "20", "0")
	})
}

// TestClient_MultiSourceNto1 exercises the settlement N:1 through the client:
// the same receivables account repeated once per receivable, each leg with
// its own metadata, net to the bank and MDR to the fee account.
func TestClient_MultiSourceNto1(t *testing.T) {
	l := NewLedger(t)
	c := newClient()
	recv := uniq("@receivables_sumup")
	bank := uniq("@bank_itau")
	fee := uniq("@fees_sumup")
	l.MustAccount(t, recv, "deposit", "")
	l.MustAccount(t, bank, "deposit", "")
	l.MustAccount(t, fee, "deposit", "")
	l.Fund(t, recv, "100.00")

	id, err := c.PostMultiSourceTransaction(context.Background(), l.OrgID, l.LedgerID, &domain.MultiSourceTransactionPayload{
		Description: "settlement batch",
		Code:        "SETTLE-" + uuid.NewString(),
		TotalAmount: decimal.RequireFromString("60.00"),
		AssetCode:   "BRL",
		Sources: []domain.TransactionSourceLeg{
			{AccountAlias: recv, Amount: decimal.RequireFromString("10.00"), Description: "R1", Metadata: map[string]any{"receivable_id": "R1"}},
			{AccountAlias: recv, Amount: decimal.RequireFromString("20.00"), Description: "R2", Metadata: map[string]any{"receivable_id": "R2"}},
			{AccountAlias: recv, Amount: decimal.RequireFromString("30.00"), Description: "R3", Metadata: map[string]any{"receivable_id": "R3"}},
		},
		DestinationAccountAlias: bank,
		Deductions: []domain.TransactionDestinationLeg{
			{AccountAlias: fee, Amount: decimal.RequireFromString("1.80"), Description: "MDR"},
		},
		Metadata: map[string]any{"settlement_id": "S1"},
	})
	if err != nil {
		t.Fatalf("PostMultiSourceTransaction: %v", err)
	}
	l.AssertBalance(t, recv, "40", "0")
	l.AssertBalance(t, bank, "58.2", "0")
	l.AssertBalance(t, fee, "1.8", "0")

	if _, err := uuid.Parse(id); err != nil {
		t.Fatalf("should return the Midaz transaction id, got %q", id)
	}
	seen := map[string]bool{}
	for _, op := range l.Operations(t, id) {
		if op["accountAlias"] == recv {
			if md, ok := op["metadata"].(map[string]any); ok {
				if rid, ok := md["receivable_id"].(string); ok {
					seen[rid] = true
				}
			}
		}
	}
	for _, rid := range []string{"R1", "R2", "R3"} {
		if !seen[rid] {
			t.Errorf("leg metadata receivable_id=%s was not sent to Midaz (operations lose per-receivable traceability)", rid)
		}
	}
}

// The Open Finance plugin posts the deposit when it arrives and the settlement writes off the sales later. The money is in
// the bank account once, and the external account ends as if the receivables had gone straight to the bank.
func TestClient_DepositThenWriteOffCountTheMoneyOnce(t *testing.T) {
	l := NewLedger(t)
	c := newClient()
	recv, bank, fee := uniq("@receivables_sumup"), uniq("@bank_itau"), uniq("@fees")
	for _, alias := range []string{recv, bank, fee} {
		l.MustAccount(t, alias, "deposit", "")
	}
	l.Fund(t, recv, "150.00") // the sales
	l.AssertBalance(t, ExternalBRL, "-150", "0")

	l.Fund(t, bank, "130.03") // the deposit: 150 of sales, less 5 of rental and 15 of a loan, plus 3 cents
	l.AssertBalance(t, bank, "130.03", "0")
	_, err := c.PostMultiSourceTransaction(context.Background(), l.OrgID, l.LedgerID, &domain.MultiSourceTransactionPayload{
		Description: "write-off", Code: "BANK-" + uuid.NewString(), TotalAmount: decimal.RequireFromString("150.00"), AssetCode: "BRL",
		Sources: []domain.TransactionSourceLeg{
			{AccountAlias: recv, Amount: decimal.RequireFromString("100.00"), Description: "R1"},
			{AccountAlias: recv, Amount: decimal.RequireFromString("50.00"), Description: "R2"},
		},
		DestinationAccountAlias: domain.ExternalBRLAccountAlias,
		Deductions: []domain.TransactionDestinationLeg{
			{AccountAlias: fee, Amount: decimal.RequireFromString("5.00"), Description: "rental"},
			{AccountAlias: domain.ExternalBRLAccountAlias, Amount: decimal.RequireFromString("15.00"), Description: "loan"},
		},
	})
	if err != nil {
		t.Fatalf("PostMultiSourceTransaction: %v", err)
	}
	l.AssertBalance(t, recv, "0", "0")
	l.AssertBalance(t, bank, "130.03", "0")
	l.AssertBalance(t, fee, "5", "0")
	l.AssertBalance(t, ExternalBRL, "-135.03", "0")
}

// The fee booked from the agreed rates is corrected by the deposit: the MDR account ends with the real one.
func TestClient_SettlementCorrectsEstimatedFees(t *testing.T) {
	l := NewLedger(t)
	c := newClient()
	ctx := context.Background()
	acquirer, recv, mdr, bank := uniq("@acquirer_pagbank"), uniq("@receivables"), uniq("@mdr"), uniq("@bank_itau")
	for _, alias := range []string{acquirer, recv, mdr, bank} {
		l.MustAccount(t, alias, "deposit", "")
	}
	l.Fund(t, acquirer, "200.00")
	book := func() {
		id, err := c.PostTransaction(ctx, l.OrgID, l.LedgerID, &domain.MidazTransactionPayload{
			Description: "sale", Code: "REC-" + uuid.NewString(), Amount: decimal.NewFromInt(100), FeeAmount: decimal.NewFromInt(3),
			FeeAccountAlias: mdr, SourceAccountAlias: acquirer, DestinationAccountAlias: recv, Pending: true,
		})
		if err != nil {
			t.Fatalf("PostTransaction: %v", err)
		}
		if err := c.CommitTransaction(ctx, l.OrgID, l.LedgerID, id); err != nil {
			t.Fatalf("CommitTransaction: %v", err)
		}
	}
	settle := func(total string, sources []domain.TransactionSourceLeg, deductions []domain.TransactionDestinationLeg) {
		t.Helper()
		sources = append(sources, domain.TransactionSourceLeg{AccountAlias: recv, Amount: decimal.NewFromInt(97), Description: "R"})
		if _, err := c.PostMultiSourceTransaction(ctx, l.OrgID, l.LedgerID, &domain.MultiSourceTransactionPayload{
			Description: "settlement", Code: "SETTLE-" + uuid.NewString(), TotalAmount: decimal.RequireFromString(total), AssetCode: "BRL",
			Sources: sources, DestinationAccountAlias: bank, Deductions: deductions,
		}); err != nil {
			t.Fatalf("PostMultiSourceTransaction: %v", err)
		}
	}

	book() // charged 1.90 instead of 3.00: the deposit brings 98.10
	settle("98.10", []domain.TransactionSourceLeg{{AccountAlias: mdr, Amount: decimal.RequireFromString("1.10"), Description: "Fees below the agreed rates"}}, nil)
	l.AssertBalance(t, mdr, "1.9", "0")
	l.AssertBalance(t, bank, "98.1", "0")

	book() // charged 3.60: the deposit brings 96.40
	settle("97", nil, []domain.TransactionDestinationLeg{{AccountAlias: mdr, Amount: decimal.RequireFromString("0.60"), Description: "Fees above the agreed rates"}})
	l.AssertBalance(t, mdr, "5.5", "0")
	l.AssertBalance(t, bank, "194.5", "0")
	l.AssertBalance(t, recv, "0", "0")
}

// Ownership is checked on the metadata, which Midaz omits from GET /accounts/alias/{alias}.
func TestClient_FindAccountBringsMetadata(t *testing.T) {
	l := NewLedger(t)
	c := newClient()
	ctx := context.Background()

	alias, company := uniq("@receivables"), uuid.NewString()
	id, err := c.CreateAccount(ctx, l.OrgID, l.LedgerID, alias, "Receivables", "deposit", nil, company)
	if err != nil {
		t.Fatal(err)
	}

	for _, ref := range []string{alias, id} {
		acc, err := c.FindAccount(ctx, l.OrgID, l.LedgerID, ref)
		if err != nil {
			t.Fatal(err)
		}
		if !acc.OwnedBy(company) || acc.OwnedBy(uuid.NewString()) {
			t.Fatalf("%s: wrong owner in metadata: %+v", ref, acc)
		}
	}
	if acc, err := c.FindAccount(ctx, l.OrgID, l.LedgerID, "@does_not_exist"); err != nil || acc != nil {
		t.Fatalf("missing alias: want nil,nil got %+v,%v", acc, err)
	}
}
