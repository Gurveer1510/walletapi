package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	wallet "github.com/Gurveer1510/walletapi/internal/wallet"
)

func TestHTTPDepositIdempotency(t *testing.T) {
	store, handler := testHandler(t)
	account := createTestAccount(t, store)
	otherAccount := createTestAccount(t, store)
	depositPath := "/accounts/" + account.ID + "/deposit"
	const key = "deposit-request"

	original := request(t, handler, http.MethodPost, depositPath, `{"amount":100}`, http.StatusOK, key)
	request(t, handler, http.MethodPost, depositPath, `{"amount":50}`, http.StatusOK)

	// A retry returns the first response, even after another deposit changes the balance.
	retryBody := `{
		"amount": 100
	}`
	replayed := request(t, handler, http.MethodPost, depositPath, retryBody, http.StatusOK, key)
	if replayed.Body.String() != original.Body.String() {
		t.Fatalf("replayed deposit = %s, want original response %s", replayed.Body, original.Body)
	}

	assertHTTPBalance(t, store, account.ID, 150)

	tests := []struct {
		name       string
		path       string
		body       string
		wantStatus int
	}{
		{
			name:       "different amount",
			path:       depositPath,
			body:       `{"amount":101}`,
			wantStatus: http.StatusConflict,
		},
		{
			name:       "different account",
			path:       "/accounts/" + otherAccount.ID + "/deposit",
			body:       `{"amount":100}`,
			wantStatus: http.StatusConflict,
		},
		{
			name:       "unknown field is still rejected on retry",
			path:       depositPath,
			body:       `{"amount":100,"unexpected":true}`,
			wantStatus: http.StatusBadRequest,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			request(t, handler, http.MethodPost, tt.path, tt.body, tt.wantStatus, key)
			assertHTTPBalance(t, store, account.ID, 150)
			assertHTTPBalance(t, store, otherAccount.ID, 0)
		})
	}
}

func TestHTTPTransferIdempotency(t *testing.T) {
	store, handler := testHandler(t)
	source := createTestAccount(t, store)
	destination := createTestAccount(t, store)
	depositPath := "/accounts/" + source.ID + "/deposit"
	const key = "shared-key"

	// Deposits and transfers can use the same key independently.
	request(t, handler, http.MethodPost, depositPath, `{"amount":150}`, http.StatusOK, key)

	body := fmt.Sprintf(`{
		"from_account_id": %q,
		"to_account_id": %q,
		"amount": 150
	}`, source.ID, destination.ID)
	original := request(t, handler, http.MethodPost, "/transfers", body, http.StatusOK, key)

	// Changing JSON field order must not turn a retry into a new transfer.
	retryBody := fmt.Sprintf(`{
		"amount": 150,
		"to_account_id": %q,
		"from_account_id": %q
	}`, destination.ID, source.ID)
	replayed := request(t, handler, http.MethodPost, "/transfers", retryBody, http.StatusOK, key)
	if replayed.Body.String() != original.Body.String() {
		t.Fatalf("replayed transfer = %s, want original response %s", replayed.Body, original.Body)
	}

	assertHTTPBalance(t, store, source.ID, 0)
	assertHTTPBalance(t, store, destination.ID, 150)

	tests := []struct {
		name          string
		fromAccountID string
		toAccountID   string
		amount        int64
	}{
		{
			name:          "different amount",
			fromAccountID: source.ID,
			toAccountID:   destination.ID,
			amount:        149,
		},
		{
			name:          "different source",
			fromAccountID: "different",
			toAccountID:   destination.ID,
			amount:        150,
		},
		{
			name:          "different destination",
			fromAccountID: source.ID,
			toAccountID:   "different",
			amount:        150,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := fmt.Sprintf(`{
				"from_account_id": %q,
				"to_account_id": %q,
				"amount": %d
			}`, tt.fromAccountID, tt.toAccountID, tt.amount)

			request(t, handler, http.MethodPost, "/transfers", body, http.StatusConflict, key)
			assertHTTPBalance(t, store, source.ID, 0)
			assertHTTPBalance(t, store, destination.ID, 150)
		})
	}
}

func TestIdempotencyKeyHeaderValidation(t *testing.T) {
	store, handler := testHandler(t)
	source := createTestAccount(t, store)
	destination := createTestAccount(t, store)
	depositPath := "/accounts/" + source.ID + "/deposit"
	transferBody := fmt.Sprintf(`{
		"from_account_id": %q,
		"to_account_id": %q,
		"amount": 1
	}`, source.ID, destination.ID)

	tests := []struct {
		name string
		keys []string
	}{
		{name: "empty", keys: []string{""}},
		{name: "whitespace", keys: []string{" "}},
		{name: "embedded space", keys: []string{"two words"}},
		{name: "non ASCII", keys: []string{"café"}},
		{name: "too long", keys: []string{strings.Repeat("x", 129)}},
		{name: "multiple header values", keys: []string{"first", "second"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			request(t, handler, http.MethodPost, depositPath, `{"amount":1}`, http.StatusBadRequest, tt.keys...)
			request(t, handler, http.MethodPost, "/transfers", transferBody, http.StatusBadRequest, tt.keys...)

			assertHTTPBalance(t, store, source.ID, 0)
			assertHTTPBalance(t, store, destination.ID, 0)
		})
	}
}

func TestIdempotencyKeyMaximumLength(t *testing.T) {
	store, handler := testHandler(t)
	account := createTestAccount(t, store)
	depositPath := "/accounts/" + account.ID + "/deposit"
	key := strings.Repeat("x", 128)

	request(t, handler, http.MethodPost, depositPath, `{"amount":1}`, http.StatusOK, key)
	request(t, handler, http.MethodPost, depositPath, `{"amount":1}`, http.StatusOK, key)

	assertHTTPBalance(t, store, account.ID, 1)
}

func createTestAccount(t *testing.T, store *wallet.Store) wallet.Account {
	t.Helper()

	account, err := store.CreateAccount(context.Background())
	if err != nil {
		t.Fatalf("create test account: %v", err)
	}

	return account
}
