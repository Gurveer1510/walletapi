package wallet

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
)

func TestDepositIdempotency(t *testing.T) {
	store := testStore(t)
	account := createAccount(t, store, 0)
	ctx := context.Background()
	original, err := store.Deposit(ctx, account.ID, 100, "deposit-1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Deposit(ctx, account.ID, 50, ""); err != nil {
		t.Fatal(err)
	}
	replayed, err := store.Deposit(ctx, account.ID, 100, "deposit-1")
	if err != nil || replayed != original || replayed.Balance != 100 {
		t.Fatalf("replay=%+v error=%v, want original=%+v", replayed, err, original)
	}
	assertBalance(t, store, account.ID, 150)

	other := createAccount(t, store, 0)
	for _, request := range []struct {
		accountID string
		amount    int64
	}{
		{account.ID, 101},
		{other.ID, 100},
	} {
		_, err := store.Deposit(ctx, request.accountID, request.amount, "deposit-1")
		if !errors.Is(err, ErrIdempotencyConflict) {
			t.Fatalf("conflict error=%v", err)
		}
	}
	assertBalance(t, store, account.ID, 150)
	assertBalance(t, store, other.ID, 0)
}

func TestTransferIdempotencyAndOperationScope(t *testing.T) {
	store := testStore(t)
	from := createAccount(t, store, 0)
	to := createAccount(t, store, 0)
	other := createAccount(t, store, 0)
	ctx := context.Background()
	// A deposit and a transfer may independently use the same key.
	if _, err := store.Deposit(ctx, from.ID, 100, "shared-key"); err != nil {
		t.Fatal(err)
	}
	original, err := store.Transfer(ctx, from.ID, to.ID, 100, "shared-key")
	if err != nil {
		t.Fatal(err)
	}
	// The source is now empty, but replay must still return the original success.
	replayed, err := store.Transfer(ctx, from.ID, to.ID, 100, "shared-key")
	if err != nil || replayed != original {
		t.Fatalf("replay=%+v error=%v, want original=%+v", replayed, err, original)
	}
	for _, request := range []Transfer{
		{FromAccountID: from.ID, ToAccountID: to.ID, Amount: 99},
		{FromAccountID: from.ID, ToAccountID: other.ID, Amount: 100},
		{FromAccountID: other.ID, ToAccountID: to.ID, Amount: 100},
	} {
		_, err := store.Transfer(ctx, request.FromAccountID, request.ToAccountID, request.Amount, "shared-key")
		if !errors.Is(err, ErrIdempotencyConflict) {
			t.Fatalf("conflict error=%v", err)
		}
	}
	assertBalance(t, store, from.ID, 0)
	assertBalance(t, store, to.ID, 100)
	assertBalance(t, store, other.ID, 0)
}

func TestFailedTransferDoesNotReserveKey(t *testing.T) {
	store := testStore(t)
	from := createAccount(t, store, 0)
	to := createAccount(t, store, 0)
	ctx := context.Background()
	if _, err := store.Transfer(ctx, from.ID, to.ID, 100, "retry"); !errors.Is(err, ErrInsufficientFunds) {
		t.Fatalf("error=%v, want insufficient funds", err)
	}
	if _, err := store.Deposit(ctx, from.ID, 100, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Transfer(ctx, from.ID, to.ID, 100, "retry"); err != nil {
		t.Fatal(err)
	}
	assertBalance(t, store, from.ID, 0)
	assertBalance(t, store, to.ID, 100)
}

func TestIdempotencyRecordFailureRollsBackMoney(t *testing.T) {
	for _, operation := range []string{"deposit", "transfer"} {
		t.Run(operation, func(t *testing.T) {
			store := testStore(t)
			from := createAccount(t, store, 100)
			to := createAccount(t, store, 0)
			_, err := store.db.Exec(`
				CREATE TRIGGER refuse_record BEFORE INSERT ON idempotency_records
				BEGIN SELECT RAISE(ABORT, 'record refused for test'); END
			`)
			if err != nil {
				t.Fatal(err)
			}
			if operation == "deposit" {
				_, err = store.Deposit(context.Background(), to.ID, 25, "retry")
			} else {
				_, err = store.Transfer(context.Background(), from.ID, to.ID, 25, "retry")
			}
			if err == nil {
				t.Fatal("expected idempotency record failure")
			}
			assertBalance(t, store, from.ID, 100)
			assertBalance(t, store, to.ID, 0)
			if _, err := store.db.Exec("DROP TRIGGER refuse_record"); err != nil {
				t.Fatal(err)
			}
			if operation == "deposit" {
				_, err = store.Deposit(context.Background(), to.ID, 25, "retry")
			} else {
				_, err = store.Transfer(context.Background(), from.ID, to.ID, 25, "retry")
			}
			if err != nil {
				t.Fatalf("retry after rollback: %v", err)
			}
			assertBalance(t, store, to.ID, 25)
		})
	}
}

func TestIdempotencyPersistsAfterReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wallet.db")
	ctx := context.Background()
	store, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	// The closure also closes a replacement store if a later assertion fails.
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	from := createAccount(t, store, 0)
	to := createAccount(t, store, 0)
	deposit, err := store.Deposit(ctx, from.ID, 100, "deposit")
	if err != nil {
		t.Fatal(err)
	}
	transfer, err := store.Transfer(ctx, from.ID, to.ID, 25, "transfer")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	store = reopened
	replayedDeposit, err := store.Deposit(ctx, from.ID, 100, "deposit")
	if err != nil || replayedDeposit != deposit {
		t.Fatalf("reopened deposit=%+v error=%v", replayedDeposit, err)
	}
	replayedTransfer, err := store.Transfer(ctx, from.ID, to.ID, 25, "transfer")
	if err != nil || replayedTransfer != transfer {
		t.Fatalf("reopened transfer=%+v error=%v", replayedTransfer, err)
	}
	assertBalance(t, store, from.ID, 75)
	assertBalance(t, store, to.ID, 25)
}

func TestConcurrentIdempotencyAcrossStores(t *testing.T) {
	for _, operation := range []string{"deposit", "transfer"} {
		t.Run(operation, func(t *testing.T) {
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
			from := createAccount(t, stores[0], 100)
			to := createAccount(t, stores[0], 0)
			const count = 16
			type result struct {
				account  Account
				transfer Transfer
				err      error
			}
			results := make(chan result, count)
			start := make(chan struct{})
			var wg sync.WaitGroup
			for i := 0; i < count; i++ {
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					<-start
					var response result
					if operation == "deposit" {
						response.account, response.err = stores[i%2].Deposit(context.Background(), to.ID, 100, "same-key")
					} else {
						response.transfer, response.err = stores[i%2].Transfer(context.Background(), from.ID, to.ID, 100, "same-key")
					}
					results <- response
				}(i)
			}
			close(start)
			wg.Wait()
			close(results)
			for response := range results {
				if response.err != nil {
					t.Errorf("unexpected concurrency error: %v", response.err)
					continue
				}
				if operation == "deposit" && response.account != (Account{ID: to.ID, Balance: 100}) {
					t.Errorf("unexpected replayed deposit: %+v", response.account)
				}
				wantTransfer := Transfer{FromAccountID: from.ID, ToAccountID: to.ID, Amount: 100}
				if operation == "transfer" && response.transfer != wantTransfer {
					t.Errorf("unexpected replayed transfer: %+v", response.transfer)
				}
			}
			assertBalance(t, stores[0], to.ID, 100)
			wantSource := int64(100)
			if operation == "transfer" {
				wantSource = 0
			}
			assertBalance(t, stores[0], from.ID, wantSource)
		})
	}
}
