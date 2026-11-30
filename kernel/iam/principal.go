package iam

import (
	"context"
	"time"

	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/cedar-policy/cedar-go"
	"github.com/google/uuid"
)

const (
	AuthMethodJWT     = "jwt"
	AuthMethodSession = "session"
	AuthMethodAPIKey  = "api_key"
)

// Principal represents the verified caller identity bound to a request context.
type Principal struct {
	UserID                 uuid.UUID
	TenantID               uuid.UUID
	OrgUnitID              uuid.UUID
	MembershipID           uuid.UUID
	SessionID              uuid.UUID
	PrincipalType          txmanager.PrincipalType
	Roles                  []string
	Scopes                 []string
	Authenticated          bool
	AuthMethod             string
	ImpersonatedByUserID   uuid.UUID
	ImpersonatedByEmail    string
	ImpersonationReason    string
	ImpersonationExpiresAt time.Time
}

// IsImpersonating reports whether this Principal is operating under an audited impersonation session.
func (p Principal) IsImpersonating() bool {
	return p.Authenticated && p.ImpersonatedByUserID != uuid.Nil
}

// ToTxContext converts p into a txmanager.TxContext carrying both effective UserID and
// ActorUserID (set when impersonating) so PostgreSQL RLS and dual-trail audit logs agree.
func (p Principal) ToTxContext(traceID string) txmanager.TxContext {
	return txmanager.TxContext{
		TenantID:      p.TenantID,
		UserID:        p.UserID,
		ActorUserID:   p.ImpersonatedByUserID,
		TraceID:       traceID,
		PrincipalType: p.PrincipalType,
	}
}

type principalCtxKey struct{}

// WithPrincipal attaches p to ctx and propagates non-secret correlation IDs
// (tenant_id, user_id) into obs when p is authenticated.
func WithPrincipal(ctx context.Context, p Principal) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if p.Authenticated {
		if p.TenantID != uuid.Nil {
			ctx = obs.WithTenantID(ctx, p.TenantID.String())
		}
		if p.UserID != uuid.Nil {
			ctx = obs.WithUserID(ctx, p.UserID.String())
		}
	}
	return context.WithValue(ctx, principalCtxKey{}, p)
}

// PrincipalFromContext returns the verified Principal from ctx, or an
// unauthenticated zero-value Principal if none is present.
func PrincipalFromContext(ctx context.Context) Principal {
	if ctx == nil {
		return Principal{}
	}
	p, _ := ctx.Value(principalCtxKey{}).(Principal)
	return p
}

// EntityUID returns the Cedar EntityUID corresponding to p.
func (p Principal) EntityUID() (cedar.EntityUID, bool) {
	switch p.PrincipalType {
	case txmanager.PrincipalUser:
		if p.UserID == uuid.Nil {
			return cedar.EntityUID{}, false
		}
		return cedar.NewEntityUID("Ygg::User", cedar.String(p.UserID.String())), true
	case txmanager.PrincipalServiceAccount:
		if p.UserID == uuid.Nil {
			return cedar.EntityUID{}, false
		}
		return cedar.NewEntityUID("Ygg::ServiceAccount", cedar.String(p.UserID.String())), true
	case txmanager.PrincipalSystem:
		id := "kernel"
		if p.UserID != uuid.Nil {
			id = p.UserID.String()
		}
		return cedar.NewEntityUID("Ygg::System", cedar.String(id)), true
	default:
		return cedar.EntityUID{}, false
	}
}
