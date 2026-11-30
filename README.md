# Wallet API

A small Go API that creates accounts, deposits paise, transfers money, and reads
balances. All monetary values are signed 64-bit integers in paise: `10000` means
INR 100. No floating-point arithmetic is used.

## Run

Requires Go 1.26 or newer and internet access for the first dependency download.
The SQLite driver is pure Go; running the application needs neither a C compiler
nor Docker. Run from this directory:

```sh
go run ./cmd/server
```

The default address is `:8080` and the database is `wallet.db` in the current
directory. Tables are initialized automatically. Override `ADDR` or `DB_PATH`
through environment variables; the database's parent directory must already exist.
`DB_PATH` is a filesystem path, not a SQLite connection string.

```sh
ADDR=127.0.0.1:8081 DB_PATH=./local.db go run ./cmd/server
```

In PowerShell, set variables before running:

```powershell
$env:ADDR = '127.0.0.1:8081'
$env:DB_PATH = './local.db'
go run ./cmd/server
```

## API

| Method | Endpoint | Successful response |
| --- | --- | --- |
| POST | `/accounts` | 201: `{"id":"...","balance":0}` |
| POST | `/accounts/{id}/deposit` | 200: `{"id":"...","balance":10000}` |
| POST | `/transfers` | 200: source ID, destination ID, and amount |
| GET | `/accounts/{id}/balance` | 200: `{"account_id":"...","balance":7500}` |

Create two accounts and substitute their returned IDs below. These examples use
Bash-style quoting; in Windows PowerShell, use `curl.exe` and its appropriate
JSON quoting, or `Invoke-RestMethod`.

```sh
curl -X POST http://localhost:8080/accounts
curl -X POST http://localhost:8080/accounts

curl -X POST http://localhost:8080/accounts/ACCOUNT_A/deposit \
  -H 'Content-Type: application/json' -d '{"amount":10000}'

curl -X POST http://localhost:8080/transfers \
  -H 'Content-Type: application/json' \
  -d '{"from_account_id":"ACCOUNT_A","to_account_id":"ACCOUNT_B","amount":2500}'

curl http://localhost:8080/accounts/ACCOUNT_A/balance
curl http://localhost:8080/accounts/ACCOUNT_B/balance

# Refused with 409; balances remain 7500 and 2500.
curl -X POST http://localhost:8080/transfers \
  -H 'Content-Type: application/json' \
  -d '{"from_account_id":"ACCOUNT_A","to_account_id":"ACCOUNT_B","amount":8000}'
```

Errors use `{"error":"message"}`. Invalid inputs, unknown JSON fields, trailing
values, and request bodies over 4096 bytes return 400. Missing accounts return
404. Insufficient funds, balance overflow, and idempotency conflicts return 409.
Unsupported methods on known routes return 405 with an `Allow` header. Unexpected failures return 500
with a generic message and are logged internally. Creation accepts an empty body
or `{}`. Deposits and transfers require a positive integer `amount`.

## Idempotency

Deposits and transfers accept an optional `Idempotency-Key` header. Use a unique
key for each intended operation, then reuse it when retrying that operation:

```sh
curl -X POST http://localhost:8080/accounts/ACCOUNT_A/deposit \
  -H 'Content-Type: application/json' -H 'Idempotency-Key: deposit-001' \
  -d '{"amount":10000}'

curl -X POST http://localhost:8080/transfers \
  -H 'Content-Type: application/json' -H 'Idempotency-Key: transfer-001' \
  -d '{"from_account_id":"ACCOUNT_A","to_account_id":"ACCOUNT_B","amount":2500}'
```

Repeating a successful request with the same key returns the original 200 response
without moving money again. For deposits, this includes the balance returned by
the original request, even if the account balance has since changed. Reusing a
key with different accounts or a different amount returns 409. Comparison uses
decoded fields, so JSON whitespace and field order do not matter.

Keys are scoped by operation: a deposit and a transfer can use the same key
independently. Within deposits, the target account is part of the request, so
using that key for a different account is a conflict. A supplied header must be
one value of 1–128 visible ASCII characters, with no spaces; invalid keys return
400. Validation errors and failed operations are not cached and do not reserve
the key. Requests without a key keep their original behavior and apply on every
successful call.

Records persist across restarts and have no expiry. The record and balance
changes commit together; failure to store the record rolls back the money
movement. The transaction's write lock serializes concurrent requests with the
same key, including requests through separate database connections.

## Design and consistency

- `cmd/server`: environment configuration, HTTP timeouts, and graceful shutdown.
- `internal/api`: standard-library `net/http` routes, JSON validation, and errors.
- `internal/wallet`: concrete SQLite store and wallet operations, using
  `database/sql` and `modernc.org/sqlite`. No forwarding service layers or mocks.

The `accounts` table has a randomly generated 128-bit hex ID,
an integer balance defaulting to zero, and a creation timestamp. A `STRICT`
table and `CHECK (balance >= 0)` reject noninteger and negative balances.
An `idempotency_records` table stores the decoded request and original response
as JSON, with a unique `(operation, key)` pair. Startup creates this table for
existing databases as well as new ones.

A transfer first verifies both accounts inside a transaction. It then debits
with `UPDATE ... WHERE balance >= amount` and checks the affected row count.
The credit only runs when `balance <= MaxInt64 - amount`. A failed credit,
including a database error, rolls back the debit. Both changes commit together.
Deposits use the same overflow guard and return their updated balance inside
the transaction. Money never passes through an unprotected read-modify-write.

SQLite uses one open connection, WAL journaling, full synchronous commits, a
five-second busy timeout, and immediate write transactions. One connection
serializes local operations and keeps this assessment easy to reason about,
at the cost of read and write throughput. Immediate transactions acquire the
writer lock before reads, including when another connection uses the same file.
The driver applies connection options whenever a new connection opens.

## Tests

### Postman collection

1. Start the API with `go run ./cmd/server`.
2. Import `postman/wallet-api.postman_collection.json` into Postman.
3. Set the collection's `baseUrl` if needed (default: `http://localhost:8080`),
   then run the entire collection in its saved order using the Collection Runner.

The 15 requests create two fresh accounts, save their IDs, and generate new
idempotency keys for each run. They check deposits, transfers, replayed responses,
key conflicts, validation failures, missing accounts, and final balances of
7500 and 2500 paise. Expected error responses have passing assertions.
No separate environment file is needed. Each run leaves its test accounts in
the database because the API has no delete endpoint.

### Go tests

```sh
go test ./...
go test -race ./...
```

Tests use real SQLite files in `t.TempDir()` and `httptest`. They cover the
successful 10000/2500 transfer, insufficient funds, invalid amounts and JSON,
missing accounts, overflow boundaries, rollback after a deliberately failed
credit, schema constraints, concurrent deposits and transfers, competing
withdrawals through two stores, and persistence after reopening the database.
Idempotency tests cover original response replay, payload conflicts, operation
scoping, header validation, rollback when record insertion fails, retries after
failure, concurrent duplicate requests through two stores, and replay after
reopening the database.
Every concurrent result is checked; unexpected database errors fail the test.
The race detector requires CGO and a compatible C compiler on supported platforms.

Full assessment checks:

```sh
go mod tidy
go fmt ./...
go vet ./...
go test ./...
go test -race ./...
go build ./...
```

## Scope and limitations

Idempotency, concurrency, and persistence stretch requirements are included.
Callers must supply a key to safely retry an ambiguous deposit or transfer.
Keys have no expiry or cleanup, so the records grow with keyed operations.
They are scoped by operation across all callers, so clients should use unique
keys (for example UUIDs). Transfer details are returned but not saved as separate
audit records; keyed responses are stored only to support replay.

There is no authentication, authorization, or immutable ledger. This is an
assessment project, not a production financial system. A single connection
limits throughput; external contention lasting beyond the busy timeout returns
a logged server error. Missing tables are initialized, but there is no general
schema migration system.

With more time, I would introduce an immutable double-entry ledger so every
balance change has an auditable record.
