# Technical Architecture & Design: Midaz Receivables Plugin

## 1. System Overview & Hexagonal Architecture

The **Midaz Receivables Plugin (`midaz-plugin-receivables`)** is designed as an autonomous, high-throughput microservice adhering strictly to **Hexagonal Architecture (Ports and Adapters)**, **CQRS (Command Query Responsibility Segregation)**, and **Strict English Nomenclature**.

```mermaid
flowchart TB
    subgraph Acquirers["External Acquirers Ecosystem"]
        SumUp["SumUp REST APIs & Webhooks"]
        PagBank["PagBank REST APIs & Webhooks"]
    end

    subgraph ReceivablesPlugin["Midaz Plugin: Receivables (Go + Fiber)"]
        direction TB
        Main["cmd/app/main.go"] --> Bootstrap["internal/bootstrap"]
        
        subgraph PortsAdapters["Hexagonal Architecture"]
            HTTPIn["Adapters: HTTP In<br/>• /api/manifest<br/>• /health<br/>• /v1/accounts/receivables<br/>• /v1/accounts/receivables/:id/connections<br/>• /v1/connections/:id/sync<br/>• /v1/webhooks/sumup/:connection_id<br/>• /v1/webhooks/pagbank/:connection_id<br/>• /v1/webhooks/matcher"]
            
            subgraph AppServices["Application Services (CQRS)"]
                CmdCreateAcc["Command: CreateReceivablesAccount"]
                CmdCreateConn["Command: CreateAcquirerConnection"]
                CmdSyncConn["Command: SyncAcquirerConnection"]
                CmdIngestSale["Command: IngestAcquirerSale"]
                CmdSettleMatch["Command: SettleMatchedReceivable"]
                CmdBootstrap["Command: EnsureAcquirerAccounts"]
                QryAcc["Query: GetReceivablesAccount"]
                QryConn["Query: ListAcquirerConnections"]
                QryCalendar["Query: GetReceivablesCalendar"]
            end
            
            subgraph Domain["Domain Layer (Core Logic)"]
                IAcquirer["Port: AcquirerProvider"]
                IMidaz["Port: MidazLedgerClient"]
                IMatcher["Port: MatcherClient"]
                IRepo["Port: ReceivablesRepository"]
            end
            
            subgraph ExtAdapters["Adapters: Out"]
                AdapterSumUp["Provider: SumUp Adapter"]
                AdapterPagBank["Provider: PagBank Adapter"]
                AdapterMidaz["HTTP Out: Midaz Client"]
                AdapterMatcher["HTTP Out: Matcher 6 Client"]
                AdapterPostgres["Storage: PostgreSQL Repository"]
            end
        end

        HTTPIn --> AppServices
        AppServices --> Domain
        IAcquirer -.-> AdapterSumUp
        IAcquirer -.-> AdapterPagBank
        IMidaz -.-> AdapterMidaz
        IMatcher -.-> AdapterMatcher
        IRepo -.-> AdapterPostgres
    end

    subgraph MidazAndMatcher["Ledger & Reconciliation Platform"]
        MidazCore["Midaz Ledger Core (v3.4.8)<br/>Port 3000 / 3001"]
        Matcher6["Matcher 6 Engine (v6.0.0-beta.1)<br/>Port 4018"]
        PluginOF["Midaz Open Finance Plugin<br/>Port 8080"]
    end

    SumUp -->|Sales & Webhooks| HTTPIn
    PagBank -->|Sales & Webhooks| HTTPIn
    AdapterMidaz -->|POST /transactions| MidazCore
    AdapterMatcher -->|POST /v1/imports/...| Matcher6
    Matcher6 -->|Approved Matches Webhook| HTTPIn
    PluginOF -.->|Pushes Bank Credits (Source B)| Matcher6
```

---

## 2. Directory Structure

The layout follows the Midaz services.

```
midaz-receivables-plugin/
├── cmd/app/main.go                 # Logger, bootstrap.InitServers and Run
├── internal/
│   ├── bootstrap/
│   │   ├── config.go               # Environment variables and their validation
│   │   ├── service.go              # InitServers (opens everything) and Run (serves until it is told to stop)
│   │   ├── app.go                  # Connects repositories and clients to the use cases, and these to the routes
│   │   └── sales-sync-worker.go    # Syncs each connection on its interval and imports the EDI inbox
│   ├── domain/                     # Entities, rules and typed errors. No database, no HTTP
│   ├── services/
│   │   ├── command/                # One file per operation that changes something (ingest-sale.go, settle-deposit.go...)
│   │   └── query/                  # One file per operation that only reads (get-sales.go, get-agenda.go...)
│   ├── adapters/
│   │   ├── http/in/                # Fiber routes, access rules and handlers. Errors become HTTP only in http.go
│   │   ├── http/out/               # Clients of Midaz and of the Open Finance plugin
│   │   ├── postgres/               # Connection, migrator and one package per entity
│   │   │   ├── account/            #   <entity>.postgresql.go, its generated _mock.go and its test
│   │   │   ├── connection/
│   │   │   ├── installment/
│   │   │   ├── sale/
│   │   │   └── migrations/         #   Embedded in the binary; new migrations go here
│   │   └── providers/              # SumUp, PagBank, Aditum and the verification of their webhooks
│   └── crypto/                     # AES-256-GCM encryption of the credentials
├── test/
│   ├── endpoints/                  # Every route over HTTP on a real PostgreSQL
│   └── integration/midaz/          # Client contract against a real Midaz
└── docs/
```

- Each repository and client declares its interface beside the implementation. `go generate ./...` rebuilds the mocks.
- Every use case, query and external call opens an OpenTelemetry span (`command.*`, `query.*`, `postgres.*`). They are exported only with `ENABLE_TELEMETRY=true` and `OTEL_EXPORTER_OTLP_ENDPOINT`.
- Each request is logged with its method, path, status, duration and `X-Request-Id`. The body and the query string are never logged.

---

## 3. Database Schema & Migration Specification (PostgreSQL)

The internal PostgreSQL database governs accounts, connections, sales, installments, and reconciliation tracking:

```sql
-- Migration: 000001_init_schema.up.sql

CREATE TYPE connection_status AS ENUM (
    'ACTIVE',
    'INACTIVE',
    'EXPIRED',
    'ERROR'
);

CREATE TYPE installment_status AS ENUM (
    'PENDING_SETTLEMENT', -- Ingested in Midaz, awaiting bank payout
    'RECONCILED',         -- Matched via Matcher 6 & settled in Midaz
    'CANCELLED',          -- Cancelled or refunded prior to payout
    'CHARGEBACK',         -- Contested by cardholder
    'OVERDUE'             -- Expected payout date passed without match
);

-- Receivables Account (1 per merchant/tenant)
CREATE TABLE IF NOT EXISTS receivables_accounts (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    organization_id UUID NOT NULL,
    ledger_id UUID NOT NULL,
    midaz_account_id UUID NOT NULL,
    account_alias VARCHAR(255) NOT NULL UNIQUE,
    checking_account_alias VARCHAR(255) NOT NULL,
    name VARCHAR(255) NOT NULL,
    status VARCHAR(50) NOT NULL DEFAULT 'ACTIVE',
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW()
);

-- Acquirer Connections (N per Receivables Account)
CREATE TABLE IF NOT EXISTS acquirer_connections (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    receivables_account_id UUID NOT NULL REFERENCES receivables_accounts(id) ON DELETE CASCADE,
    acquirer_type VARCHAR(50) NOT NULL,       -- 'SUMUP', 'PAGBANK'
    display_name VARCHAR(100) NOT NULL,
    credentials_encrypted TEXT NOT NULL,     -- AES-256-GCM encrypted base64 ciphertext
    status connection_status NOT NULL DEFAULT 'ACTIVE',
    auto_sync_enabled BOOLEAN NOT NULL DEFAULT true,
    sync_interval_minutes INT NOT NULL DEFAULT 60,
    last_sync_at TIMESTAMP WITH TIME ZONE,
    last_sync_status VARCHAR(50),
    last_sync_error TEXT,
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW(),
    CONSTRAINT uq_account_acquirer UNIQUE (receivables_account_id, acquirer_type, display_name)
);

-- Ingested Acquirer Sales
CREATE TABLE IF NOT EXISTS acquirer_sales (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    connection_id UUID NOT NULL REFERENCES acquirer_connections(id) ON DELETE CASCADE,
    receivables_account_id UUID NOT NULL REFERENCES receivables_accounts(id) ON DELETE CASCADE,
    acquirer VARCHAR(50) NOT NULL,           -- 'SUMUP', 'PAGBANK'
    nsu VARCHAR(100) NOT NULL,
    tid VARCHAR(100),
    authorization_code VARCHAR(100),
    sale_date TIMESTAMP WITH TIME ZONE NOT NULL,
    gross_amount NUMERIC(18, 4) NOT NULL,
    total_mdr_fee NUMERIC(18, 4) NOT NULL,
    total_net_amount NUMERIC(18, 4) NOT NULL,
    installments_count INT NOT NULL DEFAULT 1,
    payment_method VARCHAR(50) NOT NULL,    -- 'CREDIT_CARD', 'DEBIT_CARD', 'PIX'
    card_brand VARCHAR(50),                 -- 'VISA', 'MASTERCARD', 'ELO'
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW(),
    CONSTRAINT uq_connection_sale UNIQUE (connection_id, nsu)
);

-- Installments / Receivables Schedule
CREATE TABLE IF NOT EXISTS receivables_installments (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    sale_id UUID NOT NULL REFERENCES acquirer_sales(id) ON DELETE CASCADE,
    connection_id UUID NOT NULL REFERENCES acquirer_connections(id) ON DELETE CASCADE,
    receivables_account_id UUID NOT NULL REFERENCES receivables_accounts(id) ON DELETE CASCADE,
    acquirer VARCHAR(50) NOT NULL,
    nsu VARCHAR(100) NOT NULL,
    installment_number INT NOT NULL,
    gross_amount NUMERIC(18, 4) NOT NULL,
    mdr_fee NUMERIC(18, 4) NOT NULL,
    net_amount NUMERIC(18, 4) NOT NULL,
    expected_settlement_date DATE NOT NULL,
    actual_settlement_date DATE,
    status installment_status NOT NULL DEFAULT 'PENDING_SETTLEMENT',
    midaz_receivable_tx_id UUID,            -- Transaction ID of the D+0 agenda booking
    midaz_settlement_tx_id UUID,            -- Transaction ID of the D+X settlement transfer
    matcher_record_id VARCHAR(255),         -- Ingestion ID pushed to Matcher 6
    matcher_run_id UUID,                    -- ID of Matcher 6 execution confirming match
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW(),
    CONSTRAINT uq_connection_installment UNIQUE (connection_id, nsu, installment_number)
);

CREATE INDEX idx_installments_expected_date ON receivables_installments(expected_settlement_date, status);
CREATE INDEX idx_installments_account ON receivables_installments(receivables_account_id, status);
CREATE INDEX idx_connections_sync ON acquirer_connections(auto_sync_enabled, status);
```

---

## 4. Cryptographic Security & At-Rest Credential Encryption

To ensure PCI-DSS, LGPD, and enterprise security compliance, merchant acquirer credentials (API keys, merchant codes, OAuth tokens, client secrets) are **never stored in plaintext on disk, in database tables, or in operational logs**.

### 4.1. Cryptographic Primitives
* **Algorithm:** `AES-256-GCM` (Galois/Counter Mode) via Go standard library `crypto/aes` and `crypto/cipher`.
* **Authenticated Encryption with Associated Data (AEAD):** Guarantees both **confidentiality** and **authenticity/integrity** (tamper detection). Any unauthorized modification of the ciphertext or IV causes decryption to fail immediately.
* **Key Derivation & Provisioning:** A 256-bit (32-byte) master key is loaded at startup from the `CREDENTIALS_ENCRYPTION_KEY` environment variable (hex-encoded or 32-character string). If missing or invalid, the service aborts startup immediately (fail-fast).
* **Initialization Vector (Nonce):** A fresh 12-byte cryptographically secure random nonce is generated for **every single encryption operation** via `crypto/rand`. Nonces are never reused.
* **Storage Encoding:** The output payload is formatted as:
  $$\text{Payload} = \texttt{Base64}(\text{Nonce [12 bytes]} \parallel \text{Ciphertext [N bytes]} \parallel \text{GCM Tag [16 bytes]})$$

```mermaid
flowchart LR
    subgraph StoragePhase["1. Inbound Storage (Connection Linking)"]
        direction TB
        PlainJSON["Plaintext Credentials JSON<br/>(In-Memory Only)"]
        AESEncrypt["AES-256-GCM Encryptor<br/>• Generate 12-byte random IV<br/>• Encrypt & compute 16-byte tag"]
        B64Out["Base64 Encoded Ciphertext<br/>nonce + ciphertext + tag"]
        DBStore[("PostgreSQL: acquirer_connections<br/>credentials_encrypted (TEXT)")]
        
        PlainJSON --> AESEncrypt --> B64Out --> DBStore
    end

    subgraph RuntimePhase["2. Runtime Execution (Sync Worker / Webhook)"]
        direction TB
        DBRead[("PostgreSQL: Read Ciphertext")]
        AESDecrypt["AES-256-GCM Decryptor<br/>• Decode Base64<br/>• Extract 12-byte IV<br/>• Verify tag & decrypt"]
        PlainRuntime["Decrypted Credentials Struct<br/>(Used for Acquirer API Call)"]
        Wipe["Zeroed / Garbage Collected"]
        
        DBRead --> AESDecrypt --> PlainRuntime --> Wipe
    end
```

### 4.2. Go Implementation Contract (`internal/crypto/encryptor.go`)
```go
package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io"
)

type Encryptor interface {
	Encrypt(plaintext []byte) (string, error)
	Decrypt(ciphertextBase64 string) ([]byte, error)
}

type GCMEncryptor struct {
	key []byte
}

func NewGCMEncryptor(keyHex string) (*GCMEncryptor, error) {
	// Validates 32-byte key length and initializes encryptor
}
```

---

## 5. Idempotency & Fault Tolerance

1. **Deterministic Unique Keys:**
   - Every Midaz transaction has a deterministic code:
     - Agenda creation: `REC-<ACQUIRER>-<NSU>-<INSTALLMENT>`
     - Settlement: `SETTLE-<ACQUIRER>-<NSU>-<INSTALLMENT>`
   - Midaz rejects duplicate transaction codes natively with HTTP 409 / unique violation, guaranteeing that retried webhooks or overlapping worker batches can never duplicate ledger balance.
2. **Matcher 6 Ingestion Batching:**
   - Installments with `status = 'PENDING_SETTLEMENT'` within the settlement window ($T-3$ to $T+3$ days) are compiled into a JSON array and sent to Matcher 6 via `POST /v1/imports/contexts/{ctxId}/sources/{srcId}/upload`.
   - The Matcher record `id` matches `REC-<ACQUIRER>-<NSU>-<INSTALLMENT>`, enabling deterministic reconciliation callbacks.
3. **Graceful Degradation:**
   - If Matcher 6 is temporarily unreachable, the plugin retains the pending records and retries via exponential backoff.
   - If Midaz is temporarily unreachable during settlement, the Matcher webhook response returns HTTP 503 so Matcher re-delivers the event.
