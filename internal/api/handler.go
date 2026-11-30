package api

import (
	"log/slog"
	"net/http"
	"strings"

	wallet "github.com/Gurveer1510/walletapi/internal/wallet/store"
)

type handler struct {
	store  *wallet.Store
	logger *slog.Logger
}

// NewHandler builds the wallet HTTP routes.
func NewHandler(store *wallet.Store, logger *slog.Logger) http.Handler {
	h := &handler{store: store, logger: logger}
	mux := http.NewServeMux()
	mux.HandleFunc("/accounts", h.createAccount)
	mux.HandleFunc("/accounts/{id}/deposit", h.deposit)
	mux.HandleFunc("/accounts/{id}/balance", h.balance)
	mux.HandleFunc("/transfers", h.transfer)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "route not found", h.logger)
	})
	return mux
}

func (h *handler) createAccount(w http.ResponseWriter, r *http.Request) {
	if !h.requireMethod(w, r, http.MethodPost) {
		return
	}
	var request struct{}
	if !h.decodeJSON(w, r, &request, true) {
		return
	}

	account, err := h.store.CreateAccount(r.Context())
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, account, h.logger)
}

func (h *handler) deposit(w http.ResponseWriter, r *http.Request) {
	if !h.requireMethod(w, r, http.MethodPost) {
		return
	}
	var request struct {
		Amount int64 `json:"amount"`
	}
	if !h.decodeJSON(w, r, &request, false) {
		return
	}
	if request.Amount <= 0 {
		h.handleError(w, r, wallet.ErrInvalidAmount)
		return
	}

	key, ok := h.idempotencyKey(w, r)
	if !ok {
		return
	}
	account, err := h.store.Deposit(r.Context(), r.PathValue("id"), request.Amount, key)
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, account, h.logger)
}

func (h *handler) transfer(w http.ResponseWriter, r *http.Request) {
	if !h.requireMethod(w, r, http.MethodPost) {
		return
	}
	var request wallet.Transfer
	if !h.decodeJSON(w, r, &request, false) {
		return
	}
	if strings.TrimSpace(request.FromAccountID) == "" || strings.TrimSpace(request.ToAccountID) == "" {
		writeError(w, http.StatusBadRequest, "source and destination account IDs are required", h.logger)
		return
	}
	if request.Amount <= 0 {
		h.handleError(w, r, wallet.ErrInvalidAmount)
		return
	}
	if request.FromAccountID == request.ToAccountID {
		h.handleError(w, r, wallet.ErrSameAccount)
		return
	}

	key, ok := h.idempotencyKey(w, r)
	if !ok {
		return
	}
	transfer, err := h.store.Transfer(r.Context(), request.FromAccountID, request.ToAccountID, request.Amount, key)
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, transfer, h.logger)
}

func (h *handler) balance(w http.ResponseWriter, r *http.Request) {
	if !h.requireMethod(w, r, http.MethodGet) {
		return
	}

	balance, err := h.store.GetBalance(r.Context(), r.PathValue("id"))
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response := struct {
		AccountID string `json:"account_id"`
		Balance   int64  `json:"balance"`
	}{AccountID: r.PathValue("id"), Balance: balance}
	writeJSON(w, http.StatusOK, response, h.logger)
}

func (h *handler) requireMethod(w http.ResponseWriter, r *http.Request, method string) bool {
	if r.Method == method {
		return true
	}
	w.Header().Set("Allow", method)
	writeError(w, http.StatusMethodNotAllowed, "method not allowed", h.logger)
	return false
}
