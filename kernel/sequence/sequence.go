package sequence

import (
	"context"
	"errors"
	"fmt"
	"strings"

	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const (
	defaultPadLength int32 = 4
	minPadLength     int32 = 1
	maxPadLength     int32 = 18
)

// NextRequest configures an atomic sequence increment scoped by tenant, optional org unit, and scope key.
type NextRequest struct {
	TenantID  uuid.UUID
	OrgUnitID uuid.NullUUID
	ScopeKey  string
	Prefix    string
	PadLength int32
}

// Result contains the incremented raw counter value and its formatted document number.
type Result struct {
	Value     int64
	Formatted string
}

// Service generates gap-free, tenant-isolated atomic document sequences via PostgreSQL.
type Service struct {
	txm *txmanager.TxManager
}

// New constructs a sequence Service backed by txm.
func New(txm *txmanager.TxManager) (*Service, error) {
	if txm == nil {
		return nil, errors.New("sequence: txmanager is required")
	}
	return &Service{txm: txm}, nil
}

// NextTx atomically increments (or initializes at 1) the sequence row inside an active transaction.
func (s *Service) NextTx(ctx context.Context, tx pgx.Tx, req NextRequest) (Result, error) {
	if s == nil {
		return Result{}, errors.New("sequence: service is not initialized")
	}
	if ctx == nil {
		return Result{}, errors.New("sequence: nil context")
	}
	if tx == nil {
		return Result{}, errors.New("sequence: tx is required")
	}

	norm, err := normalizeRequest(req)
	if err != nil {
		return Result{}, err
	}

	id, err := uuid.NewV7()
	if err != nil {
		return Result{}, fmt.Errorf("sequence: generate uuid v7: %w", err)
	}

	row, err := db.New(tx).IncrementOrCreateSequence(ctx, db.IncrementOrCreateSequenceParams{
		ID:        id,
		TenantID:  norm.TenantID,
		OrgUnitID: norm.OrgUnitID,
		ScopeKey:  norm.ScopeKey,
		Prefix:    norm.Prefix,
		PadLength: norm.PadLength,
	})
	if err != nil {
		return Result{}, fmt.Errorf("sequence: increment %q: %w", norm.ScopeKey, err)
	}

	return Result{
		Value:     row.CurrentValue,
		Formatted: formatSequence(row.Prefix, row.PadLength, row.CurrentValue),
	}, nil
}

// Next wraps NextTx inside txm.WithinTx using tc's verified tenant and trace context.
func (s *Service) Next(ctx context.Context, tc txmanager.TxContext, req NextRequest) (Result, error) {
	if s == nil || s.txm == nil {
		return Result{}, errors.New("sequence: service is not initialized")
	}
	if req.TenantID == uuid.Nil {
		req.TenantID = tc.TenantID
	} else if tc.TenantID != uuid.Nil && req.TenantID != tc.TenantID {
		return Result{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "tenant_id",
			Code:    "TENANT_MISMATCH",
			I18NKey: "err.validation.tenant_mismatch",
		})
	}

	var res Result
	err := s.txm.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		var err error
		res, err = s.NextTx(ctx, tx, req)
		return err
	})
	if err != nil {
		return Result{}, err
	}
	return res, nil
}

func normalizeRequest(req NextRequest) (NextRequest, error) {
	if req.TenantID == uuid.Nil {
		return NextRequest{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "tenant_id",
			Code:    "REQUIRED",
			I18NKey: "err.validation.required",
		})
	}

	scopeKey := strings.TrimSpace(req.ScopeKey)
	if scopeKey == "" {
		return NextRequest{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "scope_key",
			Code:    "REQUIRED",
			I18NKey: "err.validation.required",
		})
	}

	padLen := req.PadLength
	if padLen == 0 {
		padLen = defaultPadLength
	}
	if padLen < minPadLength || padLen > maxPadLength {
		return NextRequest{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "pad_length",
			Code:    "OUT_OF_RANGE",
			I18NKey: "err.validation.out_of_range",
		})
	}

	req.ScopeKey = scopeKey
	req.PadLength = padLen
	return req, nil
}

func formatSequence(prefix string, padLength int32, val int64) string {
	return prefix + fmt.Sprintf("%0*d", int(padLength), val)
}
