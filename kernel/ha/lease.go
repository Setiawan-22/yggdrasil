// Package ha provides PostgreSQL-backed high-availability coordination primitives
// for multi-instance deployments: cluster leases with monotonic fencing tokens
// and a cross-instance LISTEN/NOTIFY broadcast bus.
package ha

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const (
	maxLeaseKeyLen  = 128
	minRenewStep    = 10 * time.Millisecond
	maxRenewStep    = 5 * time.Second
	releaseTimeout  = 2 * time.Second
	maxHolderIDLen  = 128
	leasePrefixDesc = "ha-lease"
)

// Lease represents an active leadership claim backed by core.cluster_leases.
type Lease struct {
	LeaseKey     string
	HolderID     string
	FencingToken int64
	AcquiredAt   time.Time
	ExpiresAt    time.Time
}

// LeaseManager coordinates single-leader election across instances using monotonic
// fencing tokens stored in core.cluster_leases via TxManager system transactions.
type LeaseManager struct {
	txm      *txmanager.TxManager
	holderID string
	logger   *slog.Logger
}

// NewLeaseManager constructs a LeaseManager for holderID. When holderID is empty,
// a unique UUIDv7-derived instance identifier is generated.
func NewLeaseManager(txm *txmanager.TxManager, holderID string, logger *slog.Logger) (*LeaseManager, error) {
	if txm == nil {
		return nil, errors.New("ha: txmanager is required")
	}
	id := strings.TrimSpace(holderID)
	if id == "" {
		uid, err := uuid.NewV7()
		if err != nil {
			return nil, fmt.Errorf("ha: generate holder id: %w", err)
		}
		id = "node-" + uid.String()
	}
	if len(id) > maxHolderIDLen {
		return nil, fmt.Errorf("ha: holder_id exceeds %d bytes", maxHolderIDLen)
	}
	if logger == nil {
		logger = obs.NewLogger(nil, slog.LevelInfo)
	}
	return &LeaseManager{
		txm:      txm,
		holderID: id,
		logger:   logger,
	}, nil
}

// HolderID returns the unique cluster node identifier used for lease claims.
func (m *LeaseManager) HolderID() string {
	if m == nil {
		return ""
	}
	return m.holderID
}

// TryAcquire attempts to acquire (or re-acquire if expired or already held by this node)
// the named lease for ttl. Returns (lease, true, nil) when won, or (Lease{}, false, nil)
// when another instance holds an unexpired lease.
func (m *LeaseManager) TryAcquire(ctx context.Context, leaseKey string, ttl time.Duration) (Lease, bool, error) {
	if m == nil || m.txm == nil {
		return Lease{}, false, errors.New("ha: lease manager is not initialized")
	}
	if ctx == nil {
		return Lease{}, false, errors.New("ha: nil context")
	}
	normKey, err := normalizeLeaseKey(leaseKey)
	if err != nil {
		return Lease{}, false, err
	}
	ttlMs, err := normalizeTTLMillis(ttl)
	if err != nil {
		return Lease{}, false, err
	}

	traceID := resolveHATraceID(ctx, leasePrefixDesc)
	var row db.CoreClusterLease
	err = m.txm.WithinSystemTx(ctx, traceID, uuid.Nil, func(tx pgx.Tx) error {
		var qErr error
		row, qErr = db.New(tx).AcquireOrRenewClusterLease(ctx, db.AcquireOrRenewClusterLeaseParams{
			LeaseKey: normKey,
			HolderID: m.holderID,
			TtlMs:    ttlMs,
		})
		return qErr
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Lease{}, false, nil
		}
		return Lease{}, false, fmt.Errorf("ha: acquire lease %q: %w", normKey, err)
	}

	return leaseFromModel(row), true, nil
}

// Renew extends an active lease held by this node matching its fencing token.
// Returns (Lease{}, false, nil) if the lease expired or was fenced by another node.
func (m *LeaseManager) Renew(ctx context.Context, lease Lease, ttl time.Duration) (Lease, bool, error) {
	if m == nil || m.txm == nil {
		return Lease{}, false, errors.New("ha: lease manager is not initialized")
	}
	if ctx == nil {
		return Lease{}, false, errors.New("ha: nil context")
	}
	normKey, err := normalizeLeaseKey(lease.LeaseKey)
	if err != nil {
		return Lease{}, false, err
	}
	if lease.FencingToken <= 0 {
		return Lease{}, false, errors.New("ha: valid fencing_token is required")
	}
	ttlMs, err := normalizeTTLMillis(ttl)
	if err != nil {
		return Lease{}, false, err
	}

	holder := lease.HolderID
	if holder == "" {
		holder = m.holderID
	}

	traceID := resolveHATraceID(ctx, leasePrefixDesc)
	var row db.CoreClusterLease
	err = m.txm.WithinSystemTx(ctx, traceID, uuid.Nil, func(tx pgx.Tx) error {
		var qErr error
		row, qErr = db.New(tx).RenewClusterLease(ctx, db.RenewClusterLeaseParams{
			LeaseKey:     normKey,
			HolderID:     holder,
			FencingToken: lease.FencingToken,
			TtlMs:        ttlMs,
		})
		return qErr
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Lease{}, false, nil
		}
		return Lease{}, false, fmt.Errorf("ha: renew lease %q: %w", normKey, err)
	}

	return leaseFromModel(row), true, nil
}

// Release relinquishes lease only if holder_id and fencing_token still match the DB row.
func (m *LeaseManager) Release(ctx context.Context, lease Lease) (bool, error) {
	if m == nil || m.txm == nil {
		return false, errors.New("ha: lease manager is not initialized")
	}
	if ctx == nil {
		return false, errors.New("ha: nil context")
	}
	normKey, err := normalizeLeaseKey(lease.LeaseKey)
	if err != nil {
		return false, err
	}
	if lease.FencingToken <= 0 {
		return false, errors.New("ha: valid fencing_token is required")
	}
	holder := lease.HolderID
	if holder == "" {
		holder = m.holderID
	}

	traceID := resolveHATraceID(ctx, leasePrefixDesc)
	var affected int64
	err = m.txm.WithinSystemTx(ctx, traceID, uuid.Nil, func(tx pgx.Tx) error {
		var qErr error
		affected, qErr = db.New(tx).ReleaseClusterLease(ctx, db.ReleaseClusterLeaseParams{
			LeaseKey:     normKey,
			HolderID:     holder,
			FencingToken: lease.FencingToken,
		})
		return qErr
	})
	if err != nil {
		return false, fmt.Errorf("ha: release lease %q: %w", normKey, err)
	}
	return affected > 0, nil
}

// RunLeaderLoop continuously attempts to hold leaseKey with automatic renewal at ttl/3.
// While this node is leader, onLeader runs with a child context that is canceled immediately
// upon lease loss or parent ctx cancellation. Returns nil when ctx is canceled.
func (m *LeaseManager) RunLeaderLoop(
	ctx context.Context,
	leaseKey string,
	ttl time.Duration,
	onLeader func(leaderCtx context.Context, lease Lease),
) error {
	if m == nil || m.txm == nil {
		return errors.New("ha: lease manager is not initialized")
	}
	if ctx == nil {
		return errors.New("ha: nil context")
	}
	if onLeader == nil {
		return errors.New("ha: onLeader callback is required")
	}
	normKey, err := normalizeLeaseKey(leaseKey)
	if err != nil {
		return err
	}
	if _, err := normalizeTTLMillis(ttl); err != nil {
		return err
	}

	step := min(max(ttl/3, minRenewStep), maxRenewStep)

	for ctx.Err() == nil {
		lease, ok, err := m.TryAcquire(ctx, normKey, ttl)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			m.logger.WarnContext(ctx, "ha lease acquire failed, retrying",
				"lease_key", normKey,
				"holder_id", m.holderID,
				"error", err,
			)
			if !sleepContext(ctx, step) {
				return nil
			}
			continue
		}
		if !ok {
			if !sleepContext(ctx, step) {
				return nil
			}
			continue
		}

		m.logger.InfoContext(ctx, "ha leadership acquired",
			"lease_key", normKey,
			"holder_id", m.holderID,
			"fencing_token", lease.FencingToken,
		)
		m.holdLeadership(ctx, lease, ttl, step, onLeader)
	}

	return nil
}

func (m *LeaseManager) holdLeadership(
	parentCtx context.Context,
	lease Lease,
	ttl time.Duration,
	step time.Duration,
	onLeader func(leaderCtx context.Context, lease Lease),
) {
	leaderCtx, cancelLeader := context.WithCancel(parentCtx)
	doneCh := make(chan struct{})
	go func(initial Lease) {
		defer close(doneCh)
		onLeader(leaderCtx, initial)
	}(lease)

	ticker := time.NewTicker(step)
	defer ticker.Stop()

	lostOrExited := false
	for !lostOrExited {
		select {
		case <-parentCtx.Done():
			lostOrExited = true
		case <-doneCh:
			lostOrExited = true
		case <-ticker.C:
			renewed, ok, err := m.Renew(parentCtx, lease, ttl)
			if err != nil {
				if parentCtx.Err() == nil {
					m.logger.WarnContext(parentCtx, "ha lease renew failed, stepping down",
						"lease_key", lease.LeaseKey,
						"holder_id", m.holderID,
						"fencing_token", lease.FencingToken,
						"error", err,
					)
				}
				lostOrExited = true
				continue
			}
			if !ok {
				m.logger.WarnContext(parentCtx, "ha lease fenced or expired, stepping down",
					"lease_key", lease.LeaseKey,
					"holder_id", m.holderID,
					"fencing_token", lease.FencingToken,
				)
				lostOrExited = true
				continue
			}
			lease = renewed
		}
	}

	cancelLeader()
	<-doneCh

	relCtx, cancelRel := context.WithTimeout(context.WithoutCancel(parentCtx), releaseTimeout)
	if _, err := m.Release(relCtx, lease); err != nil {
		m.logger.WarnContext(relCtx, "ha lease release failed",
			"lease_key", lease.LeaseKey,
			"holder_id", m.holderID,
			"fencing_token", lease.FencingToken,
			"error", err,
		)
	}
	cancelRel()
}

func leaseFromModel(row db.CoreClusterLease) Lease {
	return Lease{
		LeaseKey:     row.LeaseKey,
		HolderID:     row.HolderID,
		FencingToken: row.FencingToken,
		AcquiredAt:   row.AcquiredAt.Time,
		ExpiresAt:    row.ExpiresAt.Time,
	}
}

func normalizeLeaseKey(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > maxLeaseKeyLen {
		return "", errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "lease_key",
			Code:    "INVALID_FORMAT",
			I18NKey: "err.ha.invalid_lease_key",
		})
	}
	return trimmed, nil
}

func normalizeTTLMillis(ttl time.Duration) (int64, error) {
	if ttl <= 0 {
		return 0, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "ttl",
			Code:    "OUT_OF_RANGE",
			I18NKey: "err.validation.out_of_range",
		})
	}
	ms := ttl.Milliseconds()
	if ms < 1 {
		ms = 1
	}
	return ms, nil
}
