package wallet

import "errors"

var (
	ErrInvalidAmount       = errors.New("amount must be a positive int64 in paise")
	ErrSameAccount         = errors.New("source and destination accounts must differ")
	ErrAccountNotFound     = errors.New("account not found")
	ErrInsufficientFunds   = errors.New("insufficient funds")
	ErrBalanceOverflow     = errors.New("balance overflow")
	ErrIdempotencyConflict = errors.New("idempotency key was already used for a different request")
)

// Account holds a balance in paise.
type Account struct {
	ID      string `json:"id"`
	Balance int64  `json:"balance"`
}

// Transfer describes a completed movement of paise between accounts.
type Transfer struct {
	FromAccountID string `json:"from_account_id"`
	ToAccountID   string `json:"to_account_id"`
	Amount        int64  `json:"amount"`
}
