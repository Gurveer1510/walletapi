package wallet

import (
	"context"
	"errors"
	"math"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
)

func testStore(t *testing.T) *Store {
	t.Helper()
	store, err := Open(context.Background(), filepath.Join(t.TempDir(), "wallet.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	return store
}

func createAccount(t *testing.T, store *Store, balance int64) Account {
	t.Helper()
	account, err := store.CreateAccount(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if account.ID == "" || account.Balance != 0 {
		t.Fatalf("unexpected new account: %+v", account)
	}
	if balance > 0 {
		account, err = store.Deposit(context.Background(), account.ID, balance, "")
		if err != nil {
			t.Fatal(err)
		}
	}
	return account
}

func assertBalance(t *testing.T, store *Store, accountID string, want int64) {
	t.Helper()
	got, err := store.GetBalance(context.Background(), accountID)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("balance of %s = %d, want %d", accountID, got, want)
	}
}

func TestTransferSuccess(t *testing.T) {
	store := testStore(t)
	from := createAccount(t, store, 10000)
	to := createAccount(t, store, 0)
	if from.ID == to.ID {
		t.Fatal("account IDs must be unique")
	}

	transfer, err := store.Transfer(context.Background(), from.ID, to.ID, 2500, "")
	if err != nil {
		t.Fatal(err)
	}
	if transfer != (Transfer{FromAccountID: from.ID, ToAccountID: to.ID, Amount: 2500}) {
		t.Fatalf("unexpected transfer: %+v", transfer)
	}
	assertBalance(t, store, from.ID, 7500)
	assertBalance(t, store, to.ID, 2500)
	fromBalance, err := store.GetBalance(context.Background(), from.ID)
	if err != nil {
		t.Fatal(err)
	}
	toBalance, err := store.GetBalance(context.Background(), to.ID)
	if err != nil {
		t.Fatal(err)
	}
	if fromBalance+toBalance != 10000 {
		t.Fatal("transfer changed total funds")
	}
}

func TestTransferInsufficientFunds(t *testing.T) {
	store := testStore(t)
	from := createAccount(t, store, 1000)
	to := createAccount(t, store, 0)

	_, err := store.Transfer(context.Background(), from.ID, to.ID, 2000, "")
	if !errors.Is(err, ErrInsufficientFunds) {
		t.Fatalf("error = %v, want insufficient funds", err)
	}
	assertBalance(t, store, from.ID, 1000)
	assertBalance(t, store, to.ID, 0)
}

func TestDepositValidation(t *testing.T) {
	for _, amount := range []int64{0, -1, math.MinInt64} {
		t.Run(strconv.FormatInt(amount, 10), func(t *testing.T) {
			store := testStore(t)
			account := createAccount(t, store, 100)
			_, err := store.Deposit(context.Background(), account.ID, amount, "")
			if !errors.Is(err, ErrInvalidAmount) {
				t.Fatalf("error = %v, want invalid amount", err)
			}
			assertBalance(t, store, account.ID, 100)
		})
	}
}

func TestMissingAccount(t *testing.T) {
	store := testStore(t)
	if _, err := store.GetBalance(context.Background(), "missing"); !errors.Is(err, ErrAccountNotFound) {
		t.Fatalf("balance error = %v", err)
	}
	if _, err := store.Deposit(context.Background(), "missing", 1, ""); !errors.Is(err, ErrAccountNotFound) {
		t.Fatalf("deposit error = %v", err)
	}
}

func TestTransferValidation(t *testing.T) {
	tests := []struct {
		name    string
		amount  int64
		from    string
		to      string
		wantErr error
	}{
		{name: "zero", amount: 0, wantErr: ErrInvalidAmount},
		{name: "negative", amount: -1, wantErr: ErrInvalidAmount},
		{name: "same account", amount: 1, to: "same", wantErr: ErrSameAccount},
		{name: "missing source", amount: 1, from: "missing", wantErr: ErrAccountNotFound},
		{name: "missing destination", amount: 1, to: "missing", wantErr: ErrAccountNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := testStore(t)
			from := createAccount(t, store, 100)
			to := createAccount(t, store, 0)
			fromID, toID := from.ID, to.ID
			if tt.from == "missing" {
				fromID = "missing"
			}
			if tt.to == "missing" {
				toID = "missing"
			}
			if tt.to == "same" {
				toID = fromID
			}

			_, err := store.Transfer(context.Background(), fromID, toID, tt.amount, "")
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("error = %v, want %v", err, tt.wantErr)
			}
			assertBalance(t, store, from.ID, 100)
			assertBalance(t, store, to.ID, 0)
		})
	}
}

func TestOverflowAndRollback(t *testing.T) {
	store := testStore(t)
	full := createAccount(t, store, math.MaxInt64-1)
	account, err := store.Deposit(context.Background(), full.ID, 1, "")
	if err != nil || account.Balance != math.MaxInt64 {
		t.Fatalf("deposit to int64 limit: account=%+v error=%v", account, err)
	}
	if _, err := store.Deposit(context.Background(), full.ID, 1, ""); !errors.Is(err, ErrBalanceOverflow) {
		t.Fatalf("deposit error = %v, want overflow", err)
	}

	from := createAccount(t, store, 100)
	if _, err := store.Transfer(context.Background(), from.ID, full.ID, 1, ""); !errors.Is(err, ErrBalanceOverflow) {
		t.Fatalf("transfer error = %v, want overflow", err)
	}
	assertBalance(t, store, from.ID, 100)
	assertBalance(t, store, full.ID, math.MaxInt64)

	empty := createAccount(t, store, 0)
	if _, err := store.Transfer(context.Background(), full.ID, empty.ID, math.MaxInt64, ""); err != nil {
		t.Fatalf("transfer entire int64 balance: %v", err)
	}
	assertBalance(t, store, full.ID, 0)
	assertBalance(t, store, empty.ID, math.MaxInt64)
}

func TestRollbackAfterCreditDatabaseError(t *testing.T) {
	store := testStore(t)
	from := createAccount(t, store, 100)
	to := createAccount(t, store, 0)
	_, err := store.db.Exec(`
		CREATE TRIGGER refuse_credit BEFORE UPDATE OF balance ON accounts
		WHEN NEW.balance > OLD.balance
		BEGIN SELECT RAISE(ABORT, 'credit refused for test'); END
	`)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := store.Transfer(context.Background(), from.ID, to.ID, 25, ""); err == nil {
		t.Fatal("expected credit failure")
	}
	assertBalance(t, store, from.ID, 100)
	assertBalance(t, store, to.ID, 0)
}

func TestDatabaseConstraints(t *testing.T) {
	store := testStore(t)
	account := createAccount(t, store, 0)
	for _, query := range []string{
		"UPDATE accounts SET balance = -1 WHERE id = ?",
		"UPDATE accounts SET balance = 0.5 WHERE id = ?",
		"UPDATE accounts SET balance = 9223372036854775807 + 1 WHERE id = ?",
		"UPDATE accounts SET balance = NULL WHERE id = ?",
	} {
		if _, err := store.db.Exec(query, account.ID); err == nil {
			t.Fatalf("expected constraint failure for %s", query)
		}
	}
	assertBalance(t, store, account.ID, 0)
}

func TestConcurrentTransfers(t *testing.T) {
	store := testStore(t)
	accounts := []Account{
		createAccount(t, store, 1000),
		createAccount(t, store, 1000),
		createAccount(t, store, 1000),
	}
	const count = 90
	results := make(chan error, count)
	var wg sync.WaitGroup
	for i := 0; i < count; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := store.Transfer(context.Background(), accounts[i%3].ID, accounts[(i+1)%3].ID, 1, "")
			results <- err
		}(i)
	}
	wg.Wait()
	close(results)
	for err := range results {
		if err != nil {
			t.Errorf("unexpected concurrent transfer error: %v", err)
		}
	}
	var total int64
	for _, account := range accounts {
		balance, err := store.GetBalance(context.Background(), account.ID)
		if err != nil {
			t.Fatal(err)
		}
		if balance != 1000 {
			t.Errorf("balance = %d, want 1000", balance)
		}
		total += balance
	}
	if total != 3000 {
		t.Fatalf("total = %d, want 3000", total)
	}
}

func TestConcurrentTransfersCompeteForLimitedFunds(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shared.db")
	var stores []*Store
	for i := 0; i < 2; i++ {
		store, err := Open(context.Background(), path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := store.Close(); err != nil {
				t.Error(err)
			}
		})
		stores = append(stores, store)
	}
	from := createAccount(t, stores[0], 10)
	to := createAccount(t, stores[0], 0)
	const count = 32
	results := make(chan error, count)
	var wg sync.WaitGroup
	for i := 0; i < count; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := stores[i%2].Transfer(context.Background(), from.ID, to.ID, 1, "")
			results <- err
		}(i)
	}
	wg.Wait()
	close(results)
	succeeded, refused := 0, 0
	for err := range results {
		switch {
		case err == nil:
			succeeded++
		case errors.Is(err, ErrInsufficientFunds):
			refused++
		default:
			t.Errorf("unexpected concurrent transfer error: %v", err)
		}
	}
	if succeeded != 10 || refused != 22 {
		t.Fatalf("successes=%d refusals=%d, want 10 and 22", succeeded, refused)
	}
	assertBalance(t, stores[0], from.ID, 0)
	assertBalance(t, stores[0], to.ID, 10)
}

func TestConcurrentDeposits(t *testing.T) {
	store := testStore(t)
	account := createAccount(t, store, 0)
	const count = 32
	results := make(chan error, count)
	var wg sync.WaitGroup
	for i := 0; i < count; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := store.Deposit(context.Background(), account.ID, 1, "")
			results <- err
		}()
	}
	wg.Wait()
	close(results)
	for err := range results {
		if err != nil {
			t.Errorf("deposit failed: %v", err)
		}
	}
	assertBalance(t, store, account.ID, count)
}

func TestPersistence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wallet #1 & savings.db")
	store, err := Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	account := createAccount(t, store, 12345)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	store, err = Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	}()
	assertBalance(t, store, account.ID, 12345)
}
