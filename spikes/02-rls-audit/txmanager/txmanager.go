package txmanager

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type PrincipalType string

const (
	PrincipalUser           PrincipalType = "User"
	PrincipalServiceAccount PrincipalType = "ServiceAccount"
	PrincipalSystem         PrincipalType = "System"
)

func (p PrincipalType) Valid() bool {
	switch p {
	case PrincipalUser, PrincipalServiceAccount, PrincipalSystem:
		return true
	default:
		return false
	}
}

type TxContext struct {
	TenantID      uuid.UUID
	UserID        uuid.UUID
	TraceID       string
	PrincipalType PrincipalType
}

// TxManager owns the pgxpool.Pool unexported with no Pool() getter so business
// queries must execute inside a GUC-scoped transaction via pgx.Tx.
type TxManager struct {
	pool *pgxpool.Pool
}

func New(pool *pgxpool.Pool) (*TxManager, error) {
	if pool == nil {
		return nil, errors.New("txmanager: pool is required")
	}
	return &TxManager{pool: pool}, nil
}

const setSessionContextSQL = `SELECT
	set_config('app.tenant_id', $1, true),
	set_config('app.user_id', $2, true),
	set_config('app.trace_id', $3, true),
	set_config('app.principal_type', $4, true)`

func validateTraceID(traceID string) error {
	if strings.TrimSpace(traceID) == "" {
		return errors.New("txmanager: trace_id is required")
	}
	if strings.ContainsRune(traceID, '\x00') {
		return errors.New("txmanager: trace_id contains null byte")
	}
	return nil
}

func (m *TxManager) WithinTx(ctx context.Context, tc TxContext, fn func(pgx.Tx) error) error {
	if ctx == nil {
		return errors.New("txmanager: nil context")
	}
	if fn == nil {
		return errors.New("txmanager: callback is required")
	}
	if tc.TenantID == uuid.Nil {
		return errors.New("txmanager: tenant_id is required")
	}
	if tc.UserID == uuid.Nil {
		return errors.New("txmanager: user_id is required")
	}
	if err := validateTraceID(tc.TraceID); err != nil {
		return err
	}
	if !tc.PrincipalType.Valid() {
		return errors.New("txmanager: invalid principal_type")
	}

	return m.runTx(ctx, tc.TenantID.String(), tc.UserID.String(), tc.TraceID, string(tc.PrincipalType), fn)
}

func (m *TxManager) WithinSystemTx(ctx context.Context, traceID string, userID uuid.UUID, fn func(pgx.Tx) error) error {
	if ctx == nil {
		return errors.New("txmanager: nil context")
	}
	if fn == nil {
		return errors.New("txmanager: callback is required")
	}
	if err := validateTraceID(traceID); err != nil {
		return err
	}

	userIDStr := ""
	if userID != uuid.Nil {
		userIDStr = userID.String()
	}

	return m.runTx(ctx, "", userIDStr, traceID, string(PrincipalSystem), fn)
}

func (m *TxManager) runTx(
	ctx context.Context,
	tenantID string,
	userID string,
	traceID string,
	principalType string,
	fn func(pgx.Tx) error,
) error {
	tx, err := m.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("txmanager: begin tx: %w", err)
	}

	committed := false
	defer func() {
		if committed {
			return
		}
		// Use WithoutCancel so cancelled request contexts still roll back cleanly on the wire.
		rbCtx := context.WithoutCancel(ctx)
		if r := recover(); r != nil {
			if rbErr := tx.Rollback(rbCtx); rbErr != nil && !errors.Is(rbErr, pgx.ErrTxClosed) {
				slog.ErrorContext(rbCtx, "txmanager rollback failed after panic",
					"trace_id", traceID,
					"tenant_id", tenantID,
					"user_id", userID,
					"error", rbErr,
				)
			}
			panic(r)
		}
		if rbErr := tx.Rollback(rbCtx); rbErr != nil && !errors.Is(rbErr, pgx.ErrTxClosed) {
			slog.ErrorContext(rbCtx, "txmanager rollback failed",
				"trace_id", traceID,
				"tenant_id", tenantID,
				"user_id", userID,
				"error", rbErr,
			)
		}
	}()

	if _, err := tx.Exec(ctx, setSessionContextSQL, tenantID, userID, traceID, principalType); err != nil {
		return fmt.Errorf("txmanager: set session context: %w", err)
	}

	if err := fn(tx); err != nil {
		return fmt.Errorf("txmanager: execute tx: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("txmanager: commit tx: %w", err)
	}
	committed = true
	return nil
}
