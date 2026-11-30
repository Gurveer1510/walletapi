package wallet

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"net/url"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"
)

// Store persists wallet accounts in SQLite.
type Store struct {
	db *sql.DB
}

// Open opens a database file and initializes its schema.
func Open(ctx context.Context, path string) (*Store, error) {
	if path == "" {
		return nil, errors.New("database path is required")
	}

	absolutePath, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("resolve database path: %w", err)
	}
	uriPath := filepath.ToSlash(absolutePath)
	if !strings.HasPrefix(uriPath, "/") {
		uriPath = "/" + uriPath
	}
	options := url.Values{}
	options.Add("_pragma", "busy_timeout(5000)")
	options.Add("_pragma", "journal_mode(WAL)")
	options.Add("_pragma", "synchronous(FULL)")
	// Acquire the write lock before transaction reads, avoiding lock-upgrade races.
	options.Set("_txlock", "immediate")
	dsn := url.URL{Scheme: "file", Path: uriPath, RawQuery: options.Encode()}

	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	// One connection serializes local database work without application mutexes.
	// DSN pragmas also apply if database/sql replaces the connection.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	_, err = db.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS accounts (
			id TEXT PRIMARY KEY NOT NULL,
			balance INTEGER NOT NULL DEFAULT 0 CHECK (balance >= 0),
			created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
		) STRICT;
		CREATE TABLE IF NOT EXISTS idempotency_records (
			operation TEXT NOT NULL CHECK (operation IN ('deposit', 'transfer')),
			key TEXT NOT NULL,
			request TEXT NOT NULL,
			response TEXT NOT NULL,
			created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
			PRIMARY KEY (operation, key)
		) STRICT
	`)
	if err != nil {
		closeErr := db.Close()
		return nil, errors.Join(fmt.Errorf("initialize database: %w", err), closeErr)
	}

	return &Store{db: db}, nil
}

// Close releases the database connection.
func (s *Store) Close() error {
	return s.db.Close()
}

// CreateAccount creates an account with a server-generated ID and zero balance.
func (s *Store) CreateAccount(ctx context.Context) (Account, error) {
	var randomID [16]byte
	if _, err := rand.Read(randomID[:]); err != nil {
		return Account{}, fmt.Errorf("generate account ID: %w", err)
	}
	account := Account{ID: hex.EncodeToString(randomID[:])}

	_, err := s.db.ExecContext(ctx, "INSERT INTO accounts (id) VALUES (?)", account.ID)
	if err != nil {
		return Account{}, fmt.Errorf("create account: %w", err)
	}

	return account, nil
}

// GetBalance returns the account's balance in paise.
func (s *Store) GetBalance(ctx context.Context, accountID string) (int64, error) {
	var balance int64
	err := s.db.QueryRowContext(ctx, "SELECT balance FROM accounts WHERE id = ?", accountID).Scan(&balance)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrAccountNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("read balance: %w", err)
	}

	return balance, nil
}

// Deposit atomically adds a positive amount and returns the resulting account.
// A nonempty idempotencyKey makes retries return the original successful result.
func (s *Store) Deposit(ctx context.Context, accountID string, amount int64, idempotencyKey string) (Account, error) {
	if amount <= 0 {
		return Account{}, ErrInvalidAmount
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Account{}, fmt.Errorf("begin deposit: %w", err)
	}
	defer tx.Rollback()

	request := struct {
		AccountID string `json:"account_id"`
		Amount    int64  `json:"amount"`
	}{AccountID: accountID, Amount: amount}
	var account Account
	replayed, err := replayOperation(ctx, tx, "deposit", idempotencyKey, request, &account)
	if err != nil {
		return Account{}, err
	}
	if replayed {
		return account, nil
	}

	account.ID = request.AccountID
	err = tx.QueryRowContext(ctx, `
		UPDATE accounts SET balance = balance + ?
		WHERE id = ? AND balance <= ?
		RETURNING balance
	`, amount, accountID, math.MaxInt64-amount).Scan(&account.Balance)
	if errors.Is(err, sql.ErrNoRows) {
		if err := requireAccount(ctx, tx, accountID); err != nil {
			return Account{}, err
		}
		return Account{}, ErrBalanceOverflow
	}
	if err != nil {
		return Account{}, fmt.Errorf("deposit into account: %w", err)
	}
	if err := recordOperation(ctx, tx, "deposit", idempotencyKey, request, account); err != nil {
		return Account{}, err
	}
	if err := tx.Commit(); err != nil {
		return Account{}, fmt.Errorf("commit deposit: %w", err)
	}

	return account, nil
}

// Transfer debits and credits within one transaction, or changes neither account.
// A nonempty idempotencyKey prevents the same successful request from moving money twice.
func (s *Store) Transfer(ctx context.Context, fromAccountID, toAccountID string, amount int64, idempotencyKey string) (Transfer, error) {
	if amount <= 0 {
		return Transfer{}, ErrInvalidAmount
	}
	if fromAccountID == toAccountID {
		return Transfer{}, ErrSameAccount
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Transfer{}, fmt.Errorf("begin transfer: %w", err)
	}
	defer tx.Rollback()

	request := Transfer{FromAccountID: fromAccountID, ToAccountID: toAccountID, Amount: amount}
	var transfer Transfer
	replayed, err := replayOperation(ctx, tx, "transfer", idempotencyKey, request, &transfer)
	if err != nil {
		return Transfer{}, err
	}
	if replayed {
		return transfer, nil
	}

	for _, accountID := range []string{fromAccountID, toAccountID} {
		if err := requireAccount(ctx, tx, accountID); err != nil {
			return Transfer{}, err
		}
	}

	// The predicate prevents competing withdrawals from spending the same funds.
	result, err := tx.ExecContext(ctx, `
		UPDATE accounts SET balance = balance - ?
		WHERE id = ? AND balance >= ?
	`, amount, fromAccountID, amount)
	if err != nil {
		return Transfer{}, fmt.Errorf("debit source: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return Transfer{}, fmt.Errorf("read debit result: %w", err)
	}
	if affected == 0 {
		return Transfer{}, ErrInsufficientFunds
	}

	result, err = tx.ExecContext(ctx, `
		UPDATE accounts SET balance = balance + ?
		WHERE id = ? AND balance <= ?
	`, amount, toAccountID, math.MaxInt64-amount)
	if err != nil {
		return Transfer{}, fmt.Errorf("credit destination: %w", err)
	}
	affected, err = result.RowsAffected()
	if err != nil {
		return Transfer{}, fmt.Errorf("read credit result: %w", err)
	}
	if affected == 0 {
		return Transfer{}, ErrBalanceOverflow
	}
	if err := recordOperation(ctx, tx, "transfer", idempotencyKey, request, request); err != nil {
		return Transfer{}, err
	}
	// A failed credit or commit must never leave just the debit applied.
	if err := tx.Commit(); err != nil {
		return Transfer{}, fmt.Errorf("commit transfer: %w", err)
	}

	return request, nil
}

func requireAccount(ctx context.Context, tx *sql.Tx, accountID string) error {
	var exists int
	err := tx.QueryRowContext(ctx, "SELECT 1 FROM accounts WHERE id = ?", accountID).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrAccountNotFound
	}
	if err != nil {
		return fmt.Errorf("check account: %w", err)
	}

	return nil
}
