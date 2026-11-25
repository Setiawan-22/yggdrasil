package txmanager

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PrincipalType identifies the actor class stored in Postgres GUC app.principal_type.
type PrincipalType string

const (
	PrincipalUser           PrincipalType = "User"
	PrincipalServiceAccount PrincipalType = "ServiceAccount"
	PrincipalSystem         PrincipalType = "System"
)

// Valid reports whether p is one of the allowed Yggdrasil principal types.
func (p PrincipalType) Valid() bool {
	switch p {
	case PrincipalUser, PrincipalServiceAccount, PrincipalSystem:
		return true
	default:
		return false
	}
}

// TxContext carries the verified session GUCs required for tenant-isolated transactions.
type TxContext struct {
	TenantID      uuid.UUID
	UserID        uuid.UUID
	ActorUserID   uuid.UUID
	TraceID       string
	PrincipalType PrincipalType
}

// TxManager owns the pgxpool.Pool unexported with no Pool() getter so business
// queries must execute inside a GUC-scoped transaction via pgx.Tx.
type TxManager struct {
	pool   *pgxpool.Pool
	logger *slog.Logger
}

// New constructs a TxManager with an injected logger (falling back to JSON stdout).
func New(pool *pgxpool.Pool, logger *slog.Logger) (*TxManager, error) {
	if pool == nil {
		return nil, errors.New("txmanager: pool is required")
	}
	if logger == nil {
		logger = obs.NewLogger(nil, slog.LevelInfo)
	}
	return &TxManager{
		pool:   pool,
		logger: logger,
	}, nil
}

const setSessionContextSQL = `SELECT
	set_config('app.tenant_id', $1, true),
	set_config('app.user_id', $2, true),
	set_config('app.trace_id', $3, true),
	set_config('app.principal_type', $4, true),
	set_config('app.actor_user_id', $5, true)`

// ValidateTraceID enforces 1..64 printable ASCII bytes (0x21..0x7e) on trace IDs.
func ValidateTraceID(traceID string) error {
	if !obs.IsSafeTraceID(traceID) {
		return errors.New("txmanager: trace_id must be 1..64 printable ASCII characters (0x21..0x7e)")
	}
	return nil
}

// WithinTx executes fn inside a transaction scoped to tc.TenantID, tc.UserID,
// tc.TraceID, and tc.PrincipalType using transaction-local set_config GUCs.
func (m *TxManager) WithinTx(ctx context.Context, tc TxContext, fn func(pgx.Tx) error) error {
	if m == nil || m.pool == nil {
		return errors.New("txmanager: not initialized")
	}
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
	if err := ValidateTraceID(tc.TraceID); err != nil {
		return err
	}
	if !tc.PrincipalType.Valid() {
		return errors.New("txmanager: invalid principal_type")
	}

	actorUserIDStr := ""
	if tc.ActorUserID != uuid.Nil {
		actorUserIDStr = tc.ActorUserID.String()
	}

	return m.runTx(ctx, tc.TenantID.String(), tc.UserID.String(), tc.TraceID, string(tc.PrincipalType), actorUserIDStr, fn)
}

// WithinSystemTx executes fn inside a System-principal transaction with empty
// app.tenant_id so tenant-scoped RLS tables fail closed while global tables remain accessible.
func (m *TxManager) WithinSystemTx(ctx context.Context, traceID string, userID uuid.UUID, fn func(pgx.Tx) error) error {
	if m == nil || m.pool == nil {
		return errors.New("txmanager: not initialized")
	}
	if ctx == nil {
		return errors.New("txmanager: nil context")
	}
	if fn == nil {
		return errors.New("txmanager: callback is required")
	}
	if err := ValidateTraceID(traceID); err != nil {
		return err
	}

	userIDStr := ""
	if userID != uuid.Nil {
		userIDStr = userID.String()
	}

	return m.runTx(ctx, "", userIDStr, traceID, string(PrincipalSystem), "", fn)
}

// Ping verifies database connectivity for readiness checks (/readyz).
func (m *TxManager) Ping(ctx context.Context) error {
	if m == nil || m.pool == nil {
		return errors.New("txmanager: not initialized")
	}
	if ctx == nil {
		return errors.New("txmanager: nil context")
	}
	return m.pool.Ping(ctx)
}

func (m *TxManager) runTx(
	ctx context.Context,
	tenantID string,
	userID string,
	traceID string,
	principalType string,
	actorUserID string,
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
			m.rollback(rbCtx, tx, "txmanager rollback failed after panic", traceID, tenantID, userID)
			panic(r)
		}
		m.rollback(rbCtx, tx, "txmanager rollback failed", traceID, tenantID, userID)
	}()

	if _, err := tx.Exec(ctx, setSessionContextSQL, tenantID, userID, traceID, principalType, actorUserID); err != nil {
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

func (m *TxManager) rollback(ctx context.Context, tx pgx.Tx, msg, traceID, tenantID, userID string) {
	if rbErr := tx.Rollback(ctx); rbErr != nil && !errors.Is(rbErr, pgx.ErrTxClosed) {
		m.logger.ErrorContext(ctx, msg,
			"trace_id", traceID,
			"tenant_id", tenantID,
			"user_id", userID,
			"error", rbErr,
		)
	}
}
