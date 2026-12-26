# Midaz Plugin: Receivables & Settlement Reconciliation

An enterprise-grade plugin for the **[Midaz Ledger](https://github.com/LerianStudio/midaz)** that manages card acquirers' sales agendas (**Agenda de Recebíveis**) and posts the settlement of bank deposits against those receivables. It does not talk to any reconciliation engine: the external **Arcv reconciler** decides which deposit pays which receivables and calls this plugin's internal API.

---

## 🌟 Executive Summary & Problem Solved

Fintechs, marketplaces, and merchant aggregators operating across multiple business entities, merchant tenants, and corporate tax IDs (CNPJs) face two critical challenges:

1. **Multi-Tenant Acquirer Credential Isolation:** Each merchant possesses separate credentials with payment acquirers (e.g., SumUp, PagBank, Aditum). A single merchant may operate across multiple acquirers simultaneously. The platform must provision a designated **Receivables Account** in Midaz for each merchant and dynamically associate multiple isolated **Acquirer Connections** to that specific account.
2. **The Double-Credit Dilemma:** When a customer buys via credit card (D+0), the merchant earns an accrued future credit right. If this credit right is booked in the ledger, and 30 days later when the acquirer deposits money into the merchant's bank account an Open Finance sync credits the account again, the merchant's balance is **duplicated**.

**The Solution:**
This plugin acts as the bridge between **Card Acquirers** and **Midaz Ledger**, and exposes what the external Arcv reconciler needs:
* **Receivables Account Provisioning:** Provisions merchant receivables accounts (`@<alias>_receivables`) in Midaz and allows binding multiple acquirer credentials to them (1 Account : $N$ Connections).
* **D+0 (Sale Ingestion):** Ingests card sales from SumUp/PagBank/Aditum and books them into `@<alias>_receivables` funded from Midaz's single `@external/BRL` account through the internal `@acquirer_<name>` liquidity account (origin identified by the `origin`/`acquirer` metadata).
* **D+X (Settlement Day):** When the bank deposit arrives on a connection with `reconciliation_enabled`, `plugin-openfinance` posts it (`@external/BRL` to the bank account) and marks it as awaiting the reconciler. The reconciler reads the expected installments here (`GET /v1/installments`).
* **Midaz Settlement (Double-Entry Extinguishment):** When the reconciler pairs the deposit with receivables, it calls `POST /v1/internal/settlements` and this plugin writes them off in one Midaz transaction:
  $$\texttt{@<alias>\_receivables} \longrightarrow \texttt{@external/BRL}$$
  The receivable is cleared and the deposit, already in the bank account, is not posted again: **zero duplication**. This version and the `plugin-openfinance` that posts deposits on arrival go up together, with the reconciler stopped.

---

## 🗺️ System Architecture

```mermaid
flowchart TD
    Acq["Acquirers (SumUp, PagBank, Aditum)"] --> Ingest["Receivables plugin: ingestion + MDR split"]
    Ingest -->|"D+0: book net receivable"| Agenda["@merchant_receivables"]
    OF["Open Finance plugin"] -->|"deposit on reconciliation-enabled connection: posted, then waits"| Held["AWAITING_RECONCILIATION"]
    Rec["Arcv reconciler (external)"] -->|"GET /v1/installments"| Ingest
    Rec -->|"GET awaiting deposits"| OF
    Rec -->|"POST /v1/internal/settlements"| Settle["Receivables plugin: settlement"]
    Settle -->|"D+X: receivables -> external (+ fees)"| Liquid["@external/BRL"]
    OF -->|"on arrival: external -> bank account"| Bank["@merchant_of_bank"]
    Settle -->|"mark-processed"| OF
```

### API used by the reconciler

| Method | Route | Purpose |
| --- | --- | --- |
| `GET` | `/v1/installments?accountId=&status=&acquirer=&from=&to=&limit=&offset=` | Expected installments across accounts, each with its `receivableCode` and the date, method, brand and installment count of its sale |
| `POST` | `/v1/internal/settlements` | Requires `Authorization: Bearer <INTERNAL_API_TOKEN>`. Writes off the receivables a deposit paid |

`POST /v1/internal/settlements` body:

```json
{
  "bankTransactionId": "TX-123",
  "reconciliationId": "decision-42",
  "settlementDate": "2026-12-18T00:00:00Z",
  "items": [{ "receivableCode": "REC-SUMUP-987654321-1@5f0c2c1e7b0d4b7c9a3e2d1f0a9b8c7d", "amount": "97.00" }],
  "deductions": [{ "feeType": "MACHINE_RENTAL", "chargedBy": "SUMUP", "description": "POS rental", "amount": "49.90" }],
  "surplus": "0.03",
  "feeExcess": "0"
}
```

Receivables plus `surplus` and `feeExcess` minus `deductions` must equal the deposit. `surplus` (optional) is money that belongs to no installment, such as cents of rounding; it is already in the bank account with the deposit and is not posted here.

Sales whose fee came from the agreed rates (`feeEstimated` in the installments) are corrected with the fee the deposit reveals: above the agreed rate, a deduction of type `MDR_ADJUSTMENT`; below it, `feeExcess`. Both are posted against the MDR account, so it ends with what the acquirer really charged.

### Undone sales and lost fees

The acquirers do not say whether they give the fee of a cancelled or charged-back sale back, so each connection has a rule: `PUT /v1/connections/:id/reversal-rule` with `{"cancellation": "...", "chargeback": "..."}`, each one `ALWAYS`, `BEFORE_DEPOSIT` (the default: only while the installment was not deposited) or `NEVER`. It holds for the next sales undone. `feeReturned` in the body of `/cancel` and `/chargeback` wins over it, and `PUT /v1/connections/:id/sales/:nsu/fee-returned` corrects a sale already undone, until the acquirer takes the amount from a deposit.

The fee that does not come back is the `lostFee` of the installment. `acquirerDebitAmount` is what the acquirer still has to take: the net amount of an installment already deposited plus the lost fee. The reconciler sends the installment as `receivableCode` in the `CHARGEBACK` deduction of the deposit it was taken from; any other amount is refused with `409`. `GET /v1/reports/losses` sums it all by month, connection and reason.

A deduction of type `LOAN_REPAYMENT` is what the acquirer kept to pay back a loan it gave. It is not a fee, so it goes to `@external/BRL` and not to the fees account.

---

## ⚡ Core Capabilities

- **Multi-Tenant Acquirer Connections:** Binds multiple acquirer credentials to a single Receivables Account (1 Account : $N$ Connections) without coupling core logic to tax IDs.
- **Double-Entry Invariants:** Strictly adheres to Midaz double-entry rules. Clean mathematical boundary between *Receivables Claims* (unsettled asset) and *Liquid Cash* (settled liability).
- **Reconciler-agnostic:** No reconciliation engine client. The external reconciler reads installments and requests settlements through a token-protected internal API.
- **Inter-Plugin Protocol:** Coordinates with `plugin-openfinance` using the `reconciliation.enabled` account flag to prevent double-credit balance inflation.
- **Multi-Item & Batch Settlement ($N:1$ and $N:N$):** Consolidates multiple card installments into a single lump-sum bank wire or splits multi-merchant batches.
- **Strict English Standard:** All code, domain models, database schemas, APIs, error messages, and tests are in English.
- **Midaz Console Dynamic Discovery:** Serves `/api/manifest` allowing the plugin to mount dynamically inside the Midaz Console.
- **Embedded Database Governance:** Runs automated PostgreSQL migrations on boot using `golang-migrate` with distributed advisory locks.

### Unit tests

`go test ./...` needs no database and no network. The use cases run on generated mocks and the repositories on `sqlmock`. After changing an interface, rebuild the mocks with `go generate ./...`. The code layout is described in [docs/02](docs/02-TECHNICAL-ARCHITECTURE.md#2-directory-structure).

### Endpoint tests

`test/endpoints` calls every route through the real handlers and a real PostgreSQL. Only Midaz, Open Finance and the acquirers are faked, over HTTP. A new route without a successful call makes it fail, and so does any 5xx caused by bad input. Each test creates and drops its own database, so the user needs `CREATEDB`. Without the variable the tests are skipped.

```bash
TEST_DATABASE_URL='postgres://user:password@localhost:5432/postgres?sslmode=disable' go test ./test/endpoints
```

---

## 🛠️ Quickstart (Local Development)

### 1. Prerequisites
- Docker & Docker Compose
- Midaz Ledger running locally (v3.4.8+)
- PostgreSQL 16 (for plugin state)

### 2. Environment Configuration (`.env`)
```env
# Server
PORT=8082
ENVIRONMENT_NAME=local
LOG_LEVEL=info

# PostgreSQL
DATABASE_URL=postgres://midaz:midaz123@localhost:5432/midaz_receivables?sslmode=disable

# Midaz Ledger Core
MIDAZ_ONBOARDING_URL=http://localhost:3000
MIDAZ_TRANSACTION_URL=http://localhost:3001
MIDAZ_ORGANIZATION_ID=01948df2-0000-7000-8000-000000000001
MIDAZ_LEDGER_ID=01948df2-0000-7000-8000-000000000002

# Arcv internal API (same value in both plugins and in the reconciler; Authorization: Bearer)
INTERNAL_API_TOKEN=                # required, min 32 chars (openssl rand -hex 32)

# Arcv gateway (same value in the gateway and in every service behind it)
GATEWAY_API_TOKEN=                 # min 32 chars, different from INTERNAL_API_TOKEN

# Open Finance plugin (notified after settlement)
OPENFINANCE_PLUGIN_URL=http://localhost:8085

# OpenTelemetry (optional; the endpoint is required when enabled)
ENABLE_TELEMETRY=false
# OTEL_EXPORTER_OTLP_ENDPOINT=localhost:4317
```

The service stops when it cannot reach the database at startup or cannot listen on its address, so the orchestrator restarts it.

### 🔒 Security

The service refuses to start (`Invalid configuration`) when a required secret is missing:
`CREDENTIALS_ENCRYPTION_KEY`, `DB_PASSWORD` (unless `DATABASE_URL`/`DB_URI`) and `INTERNAL_API_TOKEN`. No secret has a default value.

Acquirer webhooks (`/v1/webhooks/{sumup|pagbank|aditum}/:connection_id`) are rejected with `401` unless they carry a valid credential for that connection:

| Acquirer | Header | Check | Connection credential |
|---|---|---|---|
| SumUp | `X-Payload-Signature` | hex HMAC-SHA256 of the raw body | `webhookSecret` (required) |
| PagBank | `x-authenticity-token` | hex SHA-256 of `<token>-<raw body>` | `token` / `apiKey` |
| Aditum | `Authorization` | Bearer/Basic equal to the token or webhook secret | `token` or `webhookSecret` |

A connection only accepts webhooks on its own acquirer route. `/v1/internal/*` requires `Authorization: Bearer <INTERNAL_API_TOKEN>` (constant-time check).

Every other `/v1` route needs one of two callers. There is no CORS: browsers only reach the plugin through the gateway.

| Token | Caller | Reach |
|---|---|---|
| `GATEWAY_API_TOKEN` | Arcv gateway, with the company in `X-Arcv-Company-Id` | Only the accounts, connections, installments and sales of that company. Anything else answers `404` |
| `INTERNAL_API_TOKEN` | Arcv reconciler and Open Finance plugin | Every company |

`company_id` is stored on the receivables account and, in Midaz, in the `arcv_company_id` metadata. When a company creates a receivables account, the mother account and the default checking account must carry its `arcv_company_id`. Accounts created before companies existed have no `company_id` and are invisible through the gateway until they are linked.

`GET /v1/internal/sales/changes?since=&afterId=&limit=` lists the sales of every company that changed after a position, for services that keep their own copy (`arcv-finance`). Send the `updatedAt` and `id` of the last sale received to get the next page.

Sales carry the `customer` (name, CPF or CNPJ, e-mail, phone) when the acquirer tells who bought: only PagBank does, for orders made on a site (`GET /orders?charge_id=` or the order webhook). `payerName` is the name on the card or on the Pix account (PagBank, Aditum) and may be of somebody else. Card machine sales usually have neither. Reversed sales also bring `reversedDay`, `reversedAmount` and `returnedFee`.

The NSU is only unique inside an acquirer connection, so every transaction code (and its Midaz idempotency key) ends with `@<connection id>`. Codes issued without it are still accepted by `/v1/internal/settlements` when they match a single connection.

---

## 📚 Detailed Documentation

All business logic, accounting rules, and technical designs are documented in depth inside the `docs/` directory:

| Document | Description |
| :--- | :--- |
| **[01 - Product Requirements (PRD)](file:///Users/adryanalencar/Documents/projetos%202/plugin-receivables/docs/01-PRODUCT-REQUIREMENTS.md)** | Multi-tenant problem statement, personas, functional requirements, and edge cases. |
| **[02 - Technical Architecture](file:///Users/adryanalencar/Documents/projetos%202/plugin-receivables/docs/02-TECHNICAL-ARCHITECTURE.md)** | Hexagonal architecture, CQRS, directory structure, PostgreSQL schemas, and 1:N connection model. |
| **[03 - Accounting & Double-Entry](file:///Users/adryanalencar/Documents/projetos%202/plugin-receivables/docs/03-ACCOUNTING-DOUBLE-ENTRY.md)** | Midaz double-entry rules, `@external` clearing accounts, D+0 and D+X payloads, and $N:1$ batch settlements. |
| **[04 - Acquirers Specification](file:///Users/adryanalencar/Documents/projetos%202/plugin-receivables/docs/04-ACQUIRER-PROVIDERS-SPEC.md)** | SumUp and PagBank integration specs with connection-scoped credentials and webhooks. |
| **[05 - Reconciliation (legacy)](file:///Users/adryanalencar/Documents/projetos%202/plugin-receivables/docs/05-MATCHER-RECONCILIATION-SPEC.md)** | Outdated: describes a direct engine integration that was removed. Reconciliation now lives in the external Arcv reconciler. |
| **[06 - Inter-Plugin Protocol](file:///Users/adryanalencar/Documents/projetos%202/plugin-receivables/docs/06-INTER-PLUGIN-PROTOCOL-OPENFINANCE.md)** | Choreography between `plugin-openfinance` and `plugin-receivables` via the `reconciliation.enabled` flag. |
| **[07 - API & Console Manifest](file:///Users/adryanalencar/Documents/projetos%202/plugin-receivables/docs/07-API-AND-MANIFEST-SPEC.md)** | Complete REST endpoints for accounts, connections, sync, webhooks, and Midaz Console manifest. |
| **[08 - Implementation Plan](file:///Users/adryanalencar/Documents/projetos%202/plugin-receivables/docs/08-IMPLEMENTATION-PLAN.md)** | 6-phase disciplined execution roadmap from domain scaffolding to container packaging. |
| **[09 - Testing Strategy](file:///Users/adryanalencar/Documents/projetos%202/plugin-receivables/docs/09-TESTING-STRATEGY.md)** | Test pyramid, unit tests, PostgreSQL integration, and edge-case simulation suites. |
