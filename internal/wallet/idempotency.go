package wallet

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

func replayOperation(ctx context.Context, tx *sql.Tx, operation, key string, request, response any) (bool, error) {
	if key == "" {
		return false, nil
	}

	var storedRequest, storedResponse string
	err := tx.QueryRowContext(ctx, `
		SELECT request, response FROM idempotency_records
		WHERE operation = ? AND key = ?
	`, operation, key).Scan(&storedRequest, &storedResponse)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read idempotency record: %w", err)
	}

	// Compare decoded request fields, so JSON whitespace and field order do not matter.
	payload, err := json.Marshal(request)
	if err != nil {
		return false, fmt.Errorf("encode idempotency request: %w", err)
	}
	if storedRequest != string(payload) {
		return false, ErrIdempotencyConflict
	}
	if err := json.Unmarshal([]byte(storedResponse), response); err != nil {
		return false, fmt.Errorf("decode idempotency response: %w", err)
	}

	return true, nil
}

func recordOperation(ctx context.Context, tx *sql.Tx, operation, key string, request, response any) error {
	if key == "" {
		return nil
	}
	payload, err := json.Marshal(request)
	if err != nil {
		return fmt.Errorf("encode idempotency request: %w", err)
	}
	result, err := json.Marshal(response)
	if err != nil {
		return fmt.Errorf("encode idempotency response: %w", err)
	}

	// This insert shares the money transaction: both changes persist or neither does.
	// Immediate transactions serialize the lookup and insert, including across stores.
	_, err = tx.ExecContext(ctx, `
		INSERT INTO idempotency_records (operation, key, request, response)
		VALUES (?, ?, ?, ?)
	`, operation, key, string(payload), string(result))
	if err != nil {
		return fmt.Errorf("save idempotency record: %w", err)
	}

	return nil
}
