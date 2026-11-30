package api

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	
	wallet "github.com/Gurveer1510/walletapi/internal/wallet/store"
)

const maxBodyBytes = 4096

func (h *handler) decodeJSON(w http.ResponseWriter, r *http.Request, destination any, allowEmpty bool) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		if allowEmpty && errors.Is(err, io.EOF) {
			return true
		}
		writeError(w, http.StatusBadRequest, "body must contain valid JSON with the expected fields and int64 amounts", h.logger)
		return false
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "body must contain exactly one JSON value within 4096 bytes", h.logger)
		return false
	}

	return true
}

func (h *handler) handleError(w http.ResponseWriter, r *http.Request, err error) {
	status := http.StatusInternalServerError
	message := "internal server error"
	switch {
	case errors.Is(err, wallet.ErrInvalidAmount):
		status, message = http.StatusBadRequest, wallet.ErrInvalidAmount.Error()
	case errors.Is(err, wallet.ErrSameAccount):
		status, message = http.StatusBadRequest, wallet.ErrSameAccount.Error()
	case errors.Is(err, wallet.ErrAccountNotFound):
		status, message = http.StatusNotFound, wallet.ErrAccountNotFound.Error()
	case errors.Is(err, wallet.ErrInsufficientFunds):
		status, message = http.StatusConflict, wallet.ErrInsufficientFunds.Error()
	case errors.Is(err, wallet.ErrBalanceOverflow):
		status, message = http.StatusConflict, wallet.ErrBalanceOverflow.Error()
	case errors.Is(err, wallet.ErrIdempotencyConflict):
		status, message = http.StatusConflict, wallet.ErrIdempotencyConflict.Error()
	default:
		h.logger.Error("request failed", "method", r.Method, "path", r.URL.Path, "error", err)
	}
	writeError(w, status, message, h.logger)
}

func (h *handler) idempotencyKey(w http.ResponseWriter, r *http.Request) (string, bool) {
	values := r.Header.Values("Idempotency-Key")
	if len(values) == 0 {
		return "", true
	}
	if len(values) != 1 || len(values[0]) == 0 || len(values[0]) > 128 {
		writeError(w, http.StatusBadRequest, "Idempotency-Key must be one value of 1 to 128 visible ASCII characters", h.logger)
		return "", false
	}
	for _, character := range values[0] {
		if character < '!' || character > '~' {
			writeError(w, http.StatusBadRequest, "Idempotency-Key must contain only visible ASCII characters", h.logger)
			return "", false
		}
	}
	return values[0], true
}

func writeError(w http.ResponseWriter, status int, message string, logger *slog.Logger) {
	writeJSON(w, status, struct {
		Error string `json:"error"`
	}{Error: message}, logger)
}

func writeJSON(w http.ResponseWriter, status int, value any, logger *slog.Logger) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		logger.Error("write response", "error", err)
	}
}
