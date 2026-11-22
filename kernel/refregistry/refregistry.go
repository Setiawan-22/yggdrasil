package refregistry

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Reference describes a cross-module dependency from a source entity to a target entity within a tenant.
type Reference struct {
	TenantID     uuid.UUID
	SourceModule string
	SourceEntity string
	SourceID     uuid.UUID
	TargetEntity string
	TargetID     uuid.UUID
}

// Service manages core.reference_registry links and enforces delete guards across modules.
type Service struct {
	txm *txmanager.TxManager
}

// New constructs a reference registry Service backed by txm.
func New(txm *txmanager.TxManager) (*Service, error) {
	if txm == nil {
		return nil, errors.New("refregistry: txmanager is required")
	}
	return &Service{txm: txm}, nil
}

// RegisterTx idempotently registers a cross-module reference within an active transaction.
func (s *Service) RegisterTx(ctx context.Context, tx pgx.Tx, ref Reference) (db.CoreReferenceRegistry, error) {
	if err := checkTxCall(s, ctx, tx); err != nil {
		return db.CoreReferenceRegistry{}, err
	}
	norm, err := normalizeReference(ref)
	if err != nil {
		return db.CoreReferenceRegistry{}, err
	}

	id, err := uuid.NewV7()
	if err != nil {
		return db.CoreReferenceRegistry{}, fmt.Errorf("refregistry: generate uuid v7: %w", err)
	}

	row, err := db.New(tx).RegisterReference(ctx, db.RegisterReferenceParams{
		ID:           id,
		TenantID:     norm.TenantID,
		SourceModule: norm.SourceModule,
		SourceEntity: norm.SourceEntity,
		SourceID:     norm.SourceID,
		TargetEntity: norm.TargetEntity,
		TargetID:     norm.TargetID,
	})
	if err != nil {
		return db.CoreReferenceRegistry{}, fmt.Errorf("refregistry: register reference: %w", err)
	}
	return row, nil
}

// UnregisterTx removes a specific source-to-target reference link inside tx.
func (s *Service) UnregisterTx(ctx context.Context, tx pgx.Tx, sourceEntity string, sourceID uuid.UUID, targetEntity string, targetID uuid.UUID) (int64, error) {
	if err := checkTxCall(s, ctx, tx); err != nil {
		return 0, err
	}
	srcEnt := strings.TrimSpace(sourceEntity)
	tgtEnt := strings.TrimSpace(targetEntity)
	if srcEnt == "" {
		return 0, requiredFieldErr("source_entity")
	}
	if sourceID == uuid.Nil {
		return 0, requiredFieldErr("source_id")
	}
	if tgtEnt == "" {
		return 0, requiredFieldErr("target_entity")
	}
	if targetID == uuid.Nil {
		return 0, requiredFieldErr("target_id")
	}

	n, err := db.New(tx).UnregisterReference(ctx, db.UnregisterReferenceParams{
		SourceEntity: srcEnt,
		SourceID:     sourceID,
		TargetEntity: tgtEnt,
		TargetID:     targetID,
	})
	if err != nil {
		return 0, fmt.Errorf("refregistry: unregister reference: %w", err)
	}
	return n, nil
}

// UnregisterBySourceTx removes all references owned by a given source entity inside tx.
func (s *Service) UnregisterBySourceTx(ctx context.Context, tx pgx.Tx, sourceEntity string, sourceID uuid.UUID) (int64, error) {
	if err := checkTxCall(s, ctx, tx); err != nil {
		return 0, err
	}
	srcEnt := strings.TrimSpace(sourceEntity)
	if srcEnt == "" {
		return 0, requiredFieldErr("source_entity")
	}
	if sourceID == uuid.Nil {
		return 0, requiredFieldErr("source_id")
	}

	n, err := db.New(tx).UnregisterAllReferencesBySource(ctx, db.UnregisterAllReferencesBySourceParams{
		SourceEntity: srcEnt,
		SourceID:     sourceID,
	})
	if err != nil {
		return 0, fmt.Errorf("refregistry: unregister by source: %w", err)
	}
	return n, nil
}

// ListTargetsTx lists all registered references pointing to targetEntity/targetID visible in tx.
func (s *Service) ListTargetsTx(ctx context.Context, tx pgx.Tx, targetEntity string, targetID uuid.UUID) ([]db.CoreReferenceRegistry, error) {
	if err := checkTxCall(s, ctx, tx); err != nil {
		return nil, err
	}
	tgtEnt := strings.TrimSpace(targetEntity)
	if tgtEnt == "" {
		return nil, requiredFieldErr("target_entity")
	}
	if targetID == uuid.Nil {
		return nil, requiredFieldErr("target_id")
	}

	rows, err := db.New(tx).ListReferencesToTarget(ctx, db.ListReferencesToTargetParams{
		TargetEntity: tgtEnt,
		TargetID:     targetID,
	})
	if err != nil {
		return nil, fmt.Errorf("refregistry: list targets: %w", err)
	}
	return rows, nil
}

// GuardDeleteTx blocks deletion with errcontract.ReferenceInUse when active references point to target.
func (s *Service) GuardDeleteTx(ctx context.Context, tx pgx.Tx, targetEntity string, targetID uuid.UUID) error {
	if err := checkTxCall(s, ctx, tx); err != nil {
		return err
	}
	tgtEnt := strings.TrimSpace(targetEntity)
	if tgtEnt == "" {
		return requiredFieldErr("target_entity")
	}
	if targetID == uuid.Nil {
		return requiredFieldErr("target_id")
	}

	count, err := db.New(tx).CountReferencesToTarget(ctx, db.CountReferencesToTargetParams{
		TargetEntity: tgtEnt,
		TargetID:     targetID,
	})
	if err != nil {
		return fmt.Errorf("refregistry: count references: %w", err)
	}
	if count > 0 {
		return errcontract.ReferenceInUse("err.integrity.reference_in_use").WithParams(map[string]string{
			"target_entity": tgtEnt,
			"count":         strconv.FormatInt(count, 10),
		})
	}
	return nil
}

func checkTxCall(s *Service, ctx context.Context, tx pgx.Tx) error {
	if s == nil {
		return errors.New("refregistry: service is not initialized")
	}
	if ctx == nil {
		return errors.New("refregistry: nil context")
	}
	if tx == nil {
		return errors.New("refregistry: tx is required")
	}
	return nil
}

func normalizeReference(ref Reference) (Reference, error) {
	if ref.TenantID == uuid.Nil {
		return Reference{}, requiredFieldErr("tenant_id")
	}
	ref.SourceModule = strings.TrimSpace(ref.SourceModule)
	if ref.SourceModule == "" {
		return Reference{}, requiredFieldErr("source_module")
	}
	ref.SourceEntity = strings.TrimSpace(ref.SourceEntity)
	if ref.SourceEntity == "" {
		return Reference{}, requiredFieldErr("source_entity")
	}
	if ref.SourceID == uuid.Nil {
		return Reference{}, requiredFieldErr("source_id")
	}
	ref.TargetEntity = strings.TrimSpace(ref.TargetEntity)
	if ref.TargetEntity == "" {
		return Reference{}, requiredFieldErr("target_entity")
	}
	if ref.TargetID == uuid.Nil {
		return Reference{}, requiredFieldErr("target_id")
	}
	return ref, nil
}

func requiredFieldErr(field string) error {
	return errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
		Field:   field,
		Code:    "REQUIRED",
		I18NKey: "err.validation.required",
	})
}
