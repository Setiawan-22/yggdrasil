package seeder

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Seed defines a checksum-versioned idempotent seed operation.
type Seed struct {
	Key          string
	TenantScoped bool
	Checksum     string
	Run          func(ctx context.Context, tx pgx.Tx) error
}

// Runner executes global and tenant-scoped seeds atomically and records checksums in core.seeder_history.
type Runner struct {
	txm    *txmanager.TxManager
	logger *slog.Logger
}

// ChecksumBytes returns the lowercase SHA-256 hex digest of the provided byte slices.
func ChecksumBytes(data ...[]byte) string {
	h := sha256.New()
	for _, b := range data {
		h.Write(b)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// New constructs a seeder Runner backed by txm and logger.
func New(txm *txmanager.TxManager, logger *slog.Logger) (*Runner, error) {
	if txm == nil {
		return nil, errors.New("seeder: txmanager is required")
	}
	if logger == nil {
		logger = obs.NewLogger(nil, slog.LevelInfo)
	}
	return &Runner{
		txm:    txm,
		logger: logger,
	}, nil
}

// RunGlobal executes non-tenant-scoped seeds atomically inside WithinSystemTx,
// skipping seeds whose recorded checksum already matches.
func (r *Runner) RunGlobal(ctx context.Context, traceID string, seeds ...Seed) error {
	if r == nil || r.txm == nil {
		return errors.New("seeder: runner is not initialized")
	}
	if ctx == nil {
		return errors.New("seeder: nil context")
	}
	if err := txmanager.ValidateTraceID(traceID); err != nil {
		return err
	}
	if err := validateSeeds(seeds, false); err != nil {
		return err
	}

	logCtx := obs.WithTraceID(ctx, traceID)
	for _, seed := range seeds {
		err := r.txm.WithinSystemTx(ctx, traceID, uuid.Nil, func(tx pgx.Tx) error {
			return r.applySeedInTx(logCtx, tx, uuid.NullUUID{}, seed)
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// RunForTenant executes tenant-scoped seeds atomically inside WithinTx for tc.TenantID,
// skipping seeds whose recorded checksum for that tenant already matches.
func (r *Runner) RunForTenant(ctx context.Context, tc txmanager.TxContext, seeds ...Seed) error {
	if r == nil || r.txm == nil {
		return errors.New("seeder: runner is not initialized")
	}
	if ctx == nil {
		return errors.New("seeder: nil context")
	}
	if tc.TenantID == uuid.Nil {
		return errors.New("seeder: tenant_id is required")
	}
	if err := txmanager.ValidateTraceID(tc.TraceID); err != nil {
		return err
	}
	if err := validateSeeds(seeds, true); err != nil {
		return err
	}

	tenantScope := uuid.NullUUID{UUID: tc.TenantID, Valid: true}
	logCtx := obs.WithTenantID(obs.WithTraceID(ctx, tc.TraceID), tc.TenantID.String())
	for _, seed := range seeds {
		err := r.txm.WithinTx(ctx, tc, func(tx pgx.Tx) error {
			return r.applySeedInTx(logCtx, tx, tenantScope, seed)
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// RunForTenantInTx executes tenant-scoped seeds atomically inside the caller's active tx
// so tenant provisioning and seed history commit or roll back together.
func (r *Runner) RunForTenantInTx(ctx context.Context, tx pgx.Tx, tc txmanager.TxContext, seeds ...Seed) error {
	if r == nil {
		return errors.New("seeder: runner is not initialized")
	}
	if ctx == nil {
		return errors.New("seeder: nil context")
	}
	if tx == nil {
		return errors.New("seeder: tx is required")
	}
	if tc.TenantID == uuid.Nil {
		return errors.New("seeder: tenant_id is required")
	}
	if err := txmanager.ValidateTraceID(tc.TraceID); err != nil {
		return err
	}
	if err := validateSeeds(seeds, true); err != nil {
		return err
	}

	tenantScope := uuid.NullUUID{UUID: tc.TenantID, Valid: true}
	logCtx := obs.WithTenantID(obs.WithTraceID(ctx, tc.TraceID), tc.TenantID.String())
	for _, seed := range seeds {
		if err := r.applySeedInTx(logCtx, tx, tenantScope, seed); err != nil {
			return err
		}
	}
	return nil
}

func (r *Runner) applySeedInTx(logCtx context.Context, tx pgx.Tx, tenantID uuid.NullUUID, seed Seed) error {
	scopeTag := "global"
	if tenantID.Valid {
		scopeTag = tenantID.UUID.String()
	}

	// Serialize concurrent boot/provisioning runners per (scope, seeder_key) until commit/rollback.
	if _, err := tx.Exec(logCtx,
		`SELECT pg_advisory_xact_lock(pg_catalog.hashtext($1), pg_catalog.hashtext($2))`,
		scopeTag, seed.Key,
	); err != nil {
		return fmt.Errorf("seeder %q acquire lock: %w", seed.Key, err)
	}

	q := db.New(tx)
	hist, err := q.GetSeederHistory(logCtx, db.GetSeederHistoryParams{
		SeederKey: seed.Key,
		TenantID:  tenantID,
	})
	if err == nil && hist.Checksum == seed.Checksum {
		r.logger.DebugContext(logCtx, "seeder skipped (checksum unchanged)",
			"seeder_key", seed.Key,
			"scope", scopeTag,
		)
		return nil
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("seeder %q lookup history: %w", seed.Key, err)
	}

	if err := seed.Run(logCtx, tx); err != nil {
		return fmt.Errorf("seeder %q run: %w", seed.Key, err)
	}

	histID, err := uuid.NewV7()
	if err != nil {
		return fmt.Errorf("seeder %q generate uuid v7: %w", seed.Key, err)
	}
	if _, err := q.UpsertSeederHistory(logCtx, db.UpsertSeederHistoryParams{
		ID:        histID,
		SeederKey: seed.Key,
		TenantID:  tenantID,
		Checksum:  seed.Checksum,
	}); err != nil {
		return fmt.Errorf("seeder %q record history: %w", seed.Key, err)
	}

	r.logger.InfoContext(logCtx, "seeder applied",
		"seeder_key", seed.Key,
		"scope", scopeTag,
	)
	return nil
}

func validateSeeds(seeds []Seed, expectTenantScoped bool) error {
	for i, s := range seeds {
		if strings.TrimSpace(s.Key) == "" {
			return fmt.Errorf("seeder: seed[%d] key is required", i)
		}
		if strings.TrimSpace(s.Checksum) == "" {
			return fmt.Errorf("seeder: seed %q checksum is required", s.Key)
		}
		if s.Run == nil {
			return fmt.Errorf("seeder: seed %q Run function is required", s.Key)
		}
		if s.TenantScoped != expectTenantScoped {
			if expectTenantScoped {
				return fmt.Errorf("seeder: seed %q must have TenantScoped=true for RunForTenant", s.Key)
			}
			return fmt.Errorf("seeder: seed %q has TenantScoped=true and cannot run in RunGlobal", s.Key)
		}
	}
	return nil
}
