package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	wallet "github.com/Gurveer1510/walletapi/internal/wallet"
)

func testHandler(t *testing.T) (*wallet.Store, http.Handler) {
	t.Helper()
	store, err := wallet.Open(context.Background(), filepath.Join(t.TempDir(), "wallet.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	return store, NewHandler(store, logger)
}

func request(t *testing.T, handler http.Handler, method, path, body string, wantStatus int, keys ...string) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for _, key := range keys {
		req.Header.Add("Idempotency-Key", key)
	}
	handler.ServeHTTP(recorder, req)
	if recorder.Code != wantStatus {
		t.Fatalf("%s %s: status=%d body=%s, want %d", method, path, recorder.Code, recorder.Body, wantStatus)
	}
	if recorder.Header().Get("Content-Type") != "application/json" || !json.Valid(recorder.Body.Bytes()) {
		t.Fatalf("expected JSON response: headers=%v body=%s", recorder.Header(), recorder.Body)
	}
	if wantStatus >= 400 {
		var response struct {
			Error string `json:"error"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil || response.Error == "" {
			t.Fatalf("expected error message: %s", recorder.Body)
		}
	}
	return recorder
}

func TestHTTPWalletFlow(t *testing.T) {
	_, handler := testHandler(t)
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client := server.Client()

	call := func(method, path, body string, status int, destination any) {
		t.Helper()
		req, err := http.NewRequest(method, server.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		response, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		if response.StatusCode != status {
			body, readErr := io.ReadAll(response.Body)
			t.Fatalf("%s %s: status=%d body=%s readError=%v", method, path, response.StatusCode, body, readErr)
		}
		if response.Header.Get("Content-Type") != "application/json" {
			t.Fatal("expected JSON content type")
		}
		if err := json.NewDecoder(response.Body).Decode(destination); err != nil {
			t.Fatal(err)
		}
	}

	var from, to wallet.Account
	call("POST", "/accounts", "", 201, &from)
	call("POST", "/accounts", "{}", 201, &to)
	if from.ID == "" || to.ID == "" || from.ID == to.ID || from.Balance != 0 || to.Balance != 0 {
		t.Fatalf("unexpected created accounts: %+v %+v", from, to)
	}
	var deposited wallet.Account
	call("POST", "/accounts/"+from.ID+"/deposit", `{"amount":10000}`, 200, &deposited)
	if deposited.ID != from.ID || deposited.Balance != 10000 {
		t.Fatalf("unexpected deposit response: %+v", deposited)
	}
	var transfer wallet.Transfer
	body := fmt.Sprintf(`{"from_account_id":%q,"to_account_id":%q,"amount":2500}`, from.ID, to.ID)
	call("POST", "/transfers", body, 200, &transfer)
	if transfer != (wallet.Transfer{FromAccountID: from.ID, ToAccountID: to.ID, Amount: 2500}) {
		t.Fatalf("unexpected transfer response: %+v", transfer)
	}
	checkBalance := func(accountID string, want int64) {
		t.Helper()
		var response struct {
			AccountID string `json:"account_id"`
			Balance   int64  `json:"balance"`
		}
		call("GET", "/accounts/"+accountID+"/balance", "", 200, &response)
		if response.AccountID != accountID || response.Balance != want {
			t.Fatalf("unexpected balance response: %+v, want %d", response, want)
		}
	}
	checkBalance(from.ID, 7500)
	checkBalance(to.ID, 2500)

	var failure struct {
		Error string `json:"error"`
	}
	body = fmt.Sprintf(`{"from_account_id":%q,"to_account_id":%q,"amount":8000}`, from.ID, to.ID)
	call("POST", "/transfers", body, 409, &failure)
	if failure.Error != "insufficient funds" {
		t.Fatalf("unexpected failure: %+v", failure)
	}
	checkBalance(from.ID, 7500)
	checkBalance(to.ID, 2500)
}

func TestDepositInvalidJSONAndAmounts(t *testing.T) {
	store, handler := testHandler(t)
	account, err := store.CreateAccount(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		body string
	}{
		{"empty", ""},
		{"malformed", `{"amount":`},
		{"unknown field", `{"amount":1,"currency":"INR"}`},
		{"trailing object", `{"amount":1} {}`},
		{"trailing garbage", `{"amount":1} broken`},
		{"trailing null", `{"amount":1} null`},
		{"missing amount", `{}`},
		{"null body", `null`},
		{"null amount", `{"amount":null}`},
		{"zero", `{"amount":0}`},
		{"negative", `{"amount":-1}`},
		{"decimal", `{"amount":1.5}`},
		{"exponent", `{"amount":1e2}`},
		{"string", `{"amount":"100"}`},
		{"boolean", `{"amount":true}`},
		{"array", `[1]`},
		{"out of int64 range", `{"amount":9223372036854775808}`},
		{"large body", `{"amount":1}` + strings.Repeat(" ", maxBodyBytes)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			request(t, handler, "POST", "/accounts/"+account.ID+"/deposit", tt.body, 400)
		})
	}
	assertHTTPBalance(t, store, account.ID, 0)
}

func TestTransferInputValidation(t *testing.T) {
	store, handler := testHandler(t)
	from, err := store.CreateAccount(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	to, err := store.CreateAccount(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Deposit(context.Background(), from.ID, 100, ""); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name   string
		body   string
		status int
	}{
		{"malformed", `{`, 400},
		{"missing IDs", `{"amount":1}`, 400},
		{"blank ID", fmt.Sprintf(`{"from_account_id":" ","to_account_id":%q,"amount":1}`, to.ID), 400},
		{"zero", fmt.Sprintf(`{"from_account_id":%q,"to_account_id":%q,"amount":0}`, from.ID, to.ID), 400},
		{"negative", fmt.Sprintf(`{"from_account_id":%q,"to_account_id":%q,"amount":-1}`, from.ID, to.ID), 400},
		{"same account", fmt.Sprintf(`{"from_account_id":%q,"to_account_id":%q,"amount":1}`, from.ID, from.ID), 400},
		{"missing source", fmt.Sprintf(`{"from_account_id":"missing","to_account_id":%q,"amount":1}`, to.ID), 404},
		{"missing destination", fmt.Sprintf(`{"from_account_id":%q,"to_account_id":"missing","amount":1}`, from.ID), 404},
		{"insufficient funds", fmt.Sprintf(`{"from_account_id":%q,"to_account_id":%q,"amount":101}`, from.ID, to.ID), 409},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			request(t, handler, "POST", "/transfers", tt.body, tt.status)
		})
	}
	assertHTTPBalance(t, store, from.ID, 100)
	assertHTTPBalance(t, store, to.ID, 0)
}

func TestOverflowHTTP(t *testing.T) {
	store, handler := testHandler(t)
	from, err := store.CreateAccount(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	to, err := store.CreateAccount(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	request(t, handler, "POST", "/accounts/"+from.ID+"/deposit", `{"amount":1}`, 200)
	request(t, handler, "POST", "/accounts/"+to.ID+"/deposit", `{"amount":9223372036854775807}`, 200)
	request(t, handler, "POST", "/accounts/"+to.ID+"/deposit", `{"amount":1}`, 409)
	body := fmt.Sprintf(`{"from_account_id":%q,"to_account_id":%q,"amount":1}`, from.ID, to.ID)
	request(t, handler, "POST", "/transfers", body, 409)
	assertHTTPBalance(t, store, from.ID, 1)
	assertHTTPBalance(t, store, to.ID, math.MaxInt64)
}

func TestRoutingAndMethods(t *testing.T) {
	_, handler := testHandler(t)
	for _, tt := range []struct {
		path   string
		method string
		allow  string
	}{
		{"/accounts", "GET", "POST"},
		{"/accounts/a/deposit", "PUT", "POST"},
		{"/accounts/a/balance", "POST", "GET"},
		{"/transfers", "DELETE", "POST"},
	} {
		response := request(t, handler, tt.method, tt.path, "", 405)
		if response.Header().Get("Allow") != tt.allow {
			t.Fatalf("Allow=%q, want %q", response.Header().Get("Allow"), tt.allow)
		}
	}
	request(t, handler, "GET", "/unknown", "", 404)
	request(t, handler, "GET", "/accounts/missing/balance", "", 404)
	request(t, handler, "POST", "/accounts/missing/deposit", `{"amount":1}`, 404)
	request(t, handler, "POST", "/accounts", `{"balance":1}`, 400)
	request(t, handler, "POST", "/accounts", `{} {}`, 400)
}

func TestInternalErrorsAreLoggedAndHidden(t *testing.T) {
	store, err := wallet.Open(context.Background(), filepath.Join(t.TempDir(), "closed.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	handler := NewHandler(store, logger)
	response := request(t, handler, "GET", "/accounts/any/balance", "", 500)
	if strings.TrimSpace(response.Body.String()) != `{"error":"internal server error"}` {
		t.Fatalf("unexpected public error: %s", response.Body)
	}
	if !strings.Contains(logs.String(), "database is closed") {
		t.Fatalf("missing internal error log: %s", &logs)
	}
}

func assertHTTPBalance(t *testing.T, store *wallet.Store, accountID string, want int64) {
	t.Helper()
	got, err := store.GetBalance(context.Background(), accountID)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("balance=%d, want %d", got, want)
	}
}
