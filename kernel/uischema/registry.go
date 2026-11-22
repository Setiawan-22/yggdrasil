package uischema

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"

	connect "connectrpc.com/connect/v2"
	uiv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/ui/v1"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/cedar-policy/cedar-go"
	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

const defaultRequiredAction = "shell.manifest.read"

// Entry holds the compiled FormSchema, GridSchema, ETag, and required Cedar action
// for a registered Protobuf message.
type Entry struct {
	Name           string
	RequiredAction string
	Descriptor     protoreflect.MessageDescriptor
	Form           *uiv1.FormSchema
	Grid           *uiv1.GridSchema
	ETag           string

	payload []byte
}

type schemaBundlePayload struct {
	Name string          `json:"name"`
	ETag string          `json:"etag"`
	Form json.RawMessage `json:"form"`
	Grid json.RawMessage `json:"grid"`
}

// Registry is a thread-safe catalog of UI schemas served over HTTP with Cedar
// authorization and SHA-256 ETag caching.
type Registry struct {
	mu      sync.RWMutex
	entries map[string]Entry
}

// NewRegistry constructs an empty UI schema Registry.
func NewRegistry() *Registry {
	return &Registry{
		entries: make(map[string]Entry),
	}
}

// RegisterMessage builds FormSchema and GridSchema for md and stores them under name.
// Empty requiredAction defaults to "shell.manifest.read".
func (r *Registry) RegisterMessage(name string, md protoreflect.MessageDescriptor, requiredAction string) error {
	if r == nil {
		return errors.New("uischema: registry is nil")
	}
	cleanName := strings.TrimSpace(name)
	if !isValidSchemaName(cleanName) {
		return fmt.Errorf("uischema: invalid schema name %q", name)
	}
	if md == nil {
		return errors.New("uischema: message descriptor is nil")
	}

	action := strings.TrimSpace(requiredAction)
	if action == "" {
		action = defaultRequiredAction
	}

	formSchema, err := BuildFormSchema(md)
	if err != nil {
		return fmt.Errorf("uischema: register %q: %w", cleanName, err)
	}
	gridSchema, err := BuildGridSchema(md)
	if err != nil {
		return fmt.Errorf("uischema: register %q: %w", cleanName, err)
	}

	formJSON, err := ExportFormJSON(formSchema)
	if err != nil {
		return fmt.Errorf("uischema: export form json %q: %w", cleanName, err)
	}
	gridJSON, err := ExportGridJSON(gridSchema)
	if err != nil {
		return fmt.Errorf("uischema: export grid json %q: %w", cleanName, err)
	}

	etag := computeBundleETag(cleanName, formJSON, gridJSON)
	payload, err := json.Marshal(schemaBundlePayload{
		Name: cleanName,
		ETag: etag,
		Form: json.RawMessage(formJSON),
		Grid: json.RawMessage(gridJSON),
	})
	if err != nil {
		return fmt.Errorf("uischema: marshal bundle %q: %w", cleanName, err)
	}

	entry := Entry{
		Name:           cleanName,
		RequiredAction: action,
		Descriptor:     md,
		Form:           formSchema,
		Grid:           gridSchema,
		ETag:           etag,
		payload:        payload,
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.entries == nil {
		r.entries = make(map[string]Entry)
	}
	if _, exists := r.entries[cleanName]; exists {
		return fmt.Errorf("uischema: duplicate schema name %q", cleanName)
	}
	r.entries[cleanName] = entry
	return nil
}

// Get returns a cloned Entry for name if registered.
func (r *Registry) Get(name string) (Entry, bool) {
	if r == nil {
		return Entry{}, false
	}
	r.mu.RLock()
	e, ok := r.entries[name]
	r.mu.RUnlock()
	if !ok {
		return Entry{}, false
	}
	e.Form = proto.Clone(e.Form).(*uiv1.FormSchema)
	e.Grid = proto.Clone(e.Grid).(*uiv1.GridSchema)
	e.payload = append([]byte(nil), e.payload...)
	return e, true
}

// Names returns all registered schema names in sorted order.
func (r *Registry) Names() []string {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	names := make([]string, 0, len(r.entries))
	for name := range r.entries {
		names = append(names, name)
	}
	r.mu.RUnlock()
	slices.Sort(names)
	return names
}

// Handler serves registered schema bundles by {name} path parameter with
// authentication, Cedar authorization, deterministic SHA-256 ETags, and errcontract JSON errors.
func (r *Registry) Handler(cedarEng *iam.CedarEngine, logger *slog.Logger) http.Handler {
	if logger == nil {
		logger = obs.NewLogger(nil, slog.LevelInfo)
	}

	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		ctx := req.Context()
		if req.Method != http.MethodGet && req.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			writeContractHTTP(w, ctx, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "err.http.method_not_allowed", nil, false)
			return
		}

		p := iam.PrincipalFromContext(ctx)
		if !p.Authenticated {
			writeContractErrorHTTP(w, ctx, errcontract.Unauthenticated("err.iam.unauthenticated"), logger)
			return
		}

		name := strings.TrimSpace(req.PathValue("name"))
		if name == "" {
			writeContractErrorHTTP(w, ctx, errcontract.NotFound("err.uischema.not_found"), logger)
			return
		}

		r.mu.RLock()
		entry, ok := r.entries[name]
		r.mu.RUnlock()
		if !ok {
			writeContractErrorHTTP(w, ctx, errcontract.NotFound("err.uischema.not_found"), logger)
			return
		}

		tenantUID, entities := buildTenantEntity(p)
		if err := iam.Authorize(ctx, cedarEng, entry.RequiredAction, tenantUID, entities); err != nil {
			writeContractErrorHTTP(w, ctx, err, logger)
			return
		}

		w.Header().Set("ETag", entry.ETag)
		w.Header().Set("Cache-Control", "private, no-cache")
		w.Header().Set("Vary", "Authorization, Cookie")

		if matchesIfNoneMatch(req.Header.Get("If-None-Match"), entry.ETag) {
			w.WriteHeader(http.StatusNotModified)
			return
		}

		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		if req.Method == http.MethodHead {
			return
		}
		_, _ = w.Write(entry.payload)
	})
}

func isValidSchemaName(name string) bool {
	if name == "" || len(name) > 256 {
		return false
	}
	if strings.Contains(name, "..") {
		return false
	}
	for i := 0; i < len(name); i++ {
		b := name[i]
		if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') ||
			b == '.' || b == '_' || b == '-' {
			continue
		}
		return false
	}
	return true
}

func computeBundleETag(name string, formJSON, gridJSON []byte) string {
	h := sha256.New()
	h.Write([]byte(name))
	h.Write([]byte{'\n'})
	h.Write(formJSON)
	h.Write([]byte{'\n'})
	h.Write(gridJSON)
	return `"` + hex.EncodeToString(h.Sum(nil)) + `"`
}

func matchesIfNoneMatch(headerVal, etag string) bool {
	if strings.TrimSpace(headerVal) == "" {
		return false
	}
	for part := range strings.SplitSeq(headerVal, ",") {
		candidate := strings.TrimSpace(part)
		if candidate == "*" || candidate == etag {
			return true
		}
		if strings.HasPrefix(candidate, "W/") && strings.TrimSpace(candidate[2:]) == etag {
			return true
		}
	}
	return false
}

func buildTenantEntity(p iam.Principal) (cedar.EntityUID, cedar.EntityGetter) {
	if p.TenantID != uuid.Nil {
		uid := cedar.NewEntityUID("Ygg::Tenant", cedar.String(p.TenantID.String()))
		return uid, cedar.EntityMap{uid: iam.NewTenantEntity(p.TenantID, "active")}
	}
	uid := cedar.NewEntityUID("Ygg::Tenant", cedar.String("global"))
	return uid, cedar.EntityMap{
		uid: cedar.Entity{
			UID:     uid,
			Parents: cedar.NewEntityUIDSet(),
			Attributes: cedar.NewRecord(cedar.RecordMap{
				"tenant_id": cedar.String("global"),
				"status":    cedar.String("active"),
			}),
			Tags: cedar.NewRecord(nil),
		},
	}
}

type httpErrorPayload struct {
	Code      string            `json:"code"`
	I18nKey   string            `json:"i18n_key"`
	Params    map[string]string `json:"params,omitempty"`
	TraceID   string            `json:"trace_id,omitempty"`
	Retryable bool              `json:"retryable,omitempty"`
}

func writeContractErrorHTTP(w http.ResponseWriter, ctx context.Context, err error, logger *slog.Logger) {
	var ce *errcontract.Error
	if errors.As(err, &ce) {
		status := httpStatusForConnectCode(ce.ConnectCode)
		if status >= 500 {
			logger.ErrorContext(ctx, "uischema internal contract error",
				"trace_id", obs.TraceIDFromContext(ctx),
				"code", ce.Code,
				"error", err,
			)
		}
		writeContractHTTP(w, ctx, status, ce.Code, ce.I18nKey, ce.Params, ce.Retryable)
		return
	}

	logger.ErrorContext(ctx, "uischema handler unexpected error",
		"trace_id", obs.TraceIDFromContext(ctx),
		"error", err,
	)
	writeContractHTTP(w, ctx, http.StatusInternalServerError, "INTERNAL_ERROR", "err.system.internal", nil, false)
}

func writeContractHTTP(w http.ResponseWriter, ctx context.Context, status int, code, i18nKey string, params map[string]string, retryable bool) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(httpErrorPayload{
		Code:      code,
		I18nKey:   i18nKey,
		Params:    params,
		TraceID:   obs.TraceIDFromContext(ctx),
		Retryable: retryable,
	})
}

func httpStatusForConnectCode(code connect.Code) int {
	switch code {
	case connect.CodeInvalidArgument:
		return http.StatusBadRequest
	case connect.CodeUnauthenticated:
		return http.StatusUnauthorized
	case connect.CodePermissionDenied:
		return http.StatusForbidden
	case connect.CodeNotFound:
		return http.StatusNotFound
	case connect.CodeAlreadyExists:
		return http.StatusConflict
	case connect.CodeFailedPrecondition:
		return http.StatusPreconditionFailed
	case connect.CodeResourceExhausted:
		return http.StatusTooManyRequests
	case connect.CodeUnavailable:
		return http.StatusServiceUnavailable
	default:
		return http.StatusInternalServerError
	}
}
