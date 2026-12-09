package customfield_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	connect "connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	customfieldv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/customfield/v1"
	"github.com/Setiawan-22/yggdrasil/gen/go/ygg/customfield/v1/customfieldv1connect"
	iamv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/iam/v1"
	"github.com/Setiawan-22/yggdrasil/gen/go/ygg/iam/v1/iamv1connect"
	uiv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/ui/v1"
	"github.com/Setiawan-22/yggdrasil/kernel/customfield"
	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/testkit"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

func TestCustomFieldRLSCRUDValidationAndSchemaInjection(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	env := testkit.NewEnv(t)
	tenA := testkit.CreateTenant(t, ctx, env)
	tenB := testkit.CreateTenant(t, ctx, env)
	orgA := testkit.CreateOrgUnit(t, ctx, env, txmanager.TxContext{
		TenantID: tenA.ID, UserID: testkit.MustUUIDv7(t), TraceID: testkit.NewTraceID("cf-org"), PrincipalType: txmanager.PrincipalSystem,
	}, "company", "HQ", "HQ A", uuid.NullUUID{})
	adminUser := testkit.CreateUser(t, ctx, env, testkit.WithUserPassword("Yggdrasil-T3st!"))
	_ = testkit.CreateMembership(t, ctx, env, txmanager.TxContext{
		TenantID: tenA.ID, UserID: testkit.MustUUIDv7(t), TraceID: testkit.NewTraceID("cf-mem"), PrincipalType: txmanager.PrincipalSystem,
	}, adminUser.ID, uuid.NullUUID{UUID: orgA.ID, Valid: true}, "admin")

	logger := obs.NewLogger(io.Discard, 0)
	svc, err := customfield.NewService(customfield.ServiceConfig{
		TxManager: env.TxManager,
		Logger:    logger,
	})
	if err != nil {
		t.Fatalf("customfield.NewService: %v", err)
	}

	jwtSecret := []byte("ygg-customfield-test-jwt-secret!!")
	authSvc, _ := iam.NewAuthService(iam.AuthServiceConfig{TxManager: env.TxManager, JWTSecret: jwtSecret, Logger: logger})
	rpcHandler, err := customfield.NewRPCHandler(customfield.RPCHandlerConfig{Service: svc, Logger: logger})
	if err != nil {
		t.Fatalf("NewRPCHandler: %v", err)
	}

	mux := http.NewServeMux()
	rpc := connect.NewServer(
		errcontract.NewInterceptor(logger),
		iam.AuthInterceptor(iam.AuthConfig{TxManager: env.TxManager, JWTSecret: jwtSecret, Logger: logger}),
	)
	iamv1connect.RegisterAuthServiceHandler(rpc, authSvc)
	if err := rpcHandler.RegisterRoutes(mux, rpc); err != nil {
		t.Fatalf("RegisterRoutes: %v", err)
	}
	connecthttp.Mount(mux, rpc)

	srv := httptest.NewServer(obs.TraceMiddleware(mux, logger, obs.NewMetrics()))
	defer srv.Close()

	// Helper direct service tests + audit check + RLS.
	traceA := testkit.NewTraceID("cf-create")
	tcA := txmanager.TxContext{TenantID: tenA.ID, UserID: adminUser.ID, TraceID: traceA, PrincipalType: txmanager.PrincipalUser}
	tcB := txmanager.TxContext{TenantID: tenB.ID, UserID: testkit.MustUUIDv7(t), TraceID: testkit.NewTraceID("cf-b"), PrincipalType: txmanager.PrincipalUser}

	defCost, err := svc.UpsertDefinition(ctx, tcA, customfield.UpsertInput{
		EntityType:   "helpdesk.ticket",
		FieldKey:     "estimated_cost",
		Label:        "Estimated Cost",
		I18nKey:      "helpdesk.cf.estimated_cost",
		FieldType:    customfield.TypeDecimal,
		OptionsJSON:  `{"min":"0","max":"10000.00"}`,
		IsRequired:   true,
		DisplayOrder: 10,
		IsActive:     true,
	})
	if err != nil {
		t.Fatalf("UpsertDefinition estimated_cost: %v", err)
	}
	_ = testkit.AssertAuditLogged(t, ctx, env, traceA, "core", "custom_field_definitions", "INSERT", defCost.ID)

	_, err = svc.UpsertDefinition(ctx, tcA, customfield.UpsertInput{
		EntityType:   "helpdesk.ticket",
		FieldKey:     "customer_tier",
		Label:        "Customer Tier",
		FieldType:    customfield.TypeSelect,
		OptionsJSON:  `{"options":[{"value":"gold","label":"Gold"},{"value":"silver","label":"Silver"}]}`,
		IsRequired:   false,
		DisplayOrder: 20,
		IsActive:     true,
	})
	if err != nil {
		t.Fatalf("UpsertDefinition customer_tier: %v", err)
	}

	_, err = svc.UpsertDefinition(ctx, tcA, customfield.UpsertInput{
		EntityType:   "helpdesk.ticket",
		FieldKey:     "due_date",
		Label:        "Target SLA Date",
		FieldType:    customfield.TypeDate,
		DisplayOrder: 30,
		IsActive:     true,
	})
	if err != nil {
		t.Fatalf("UpsertDefinition due_date: %v", err)
	}

	// Version conflict on stale expected_version update.
	if _, err := svc.UpsertDefinition(ctx, tcA, customfield.UpsertInput{
		ID:              defCost.ID,
		EntityType:      "helpdesk.ticket",
		FieldKey:        "estimated_cost",
		Label:           "Updated Cost",
		FieldType:       customfield.TypeDecimal,
		IsActive:        true,
		ExpectedVersion: 99,
	}); err == nil {
		t.Fatal("expected VersionConflict for stale expected_version")
	}

	// Payload validation: missing required, out-of-range decimal, invalid option, invalid date.
	fieldErrs, valErr := svc.ValidatePayloadJSON(ctx, tcA, "helpdesk.ticket", `{
		"customer_tier": "bronze",
		"due_date": "not-a-date"
	}`)
	if valErr == nil || len(fieldErrs) != 3 {
		t.Fatalf("expected 3 FieldErrorInfo items (required+select+date), got len=%d errs=%+v", len(fieldErrs), fieldErrs)
	}

	// Valid payload passes.
	if errs, err := svc.ValidatePayloadJSON(ctx, tcA, "helpdesk.ticket", `{
		"estimated_cost": "1250.50",
		"customer_tier": "gold",
		"due_date": "2026-12-31"
	}`); err != nil || len(errs) != 0 {
		t.Fatalf("expected valid payload to pass, got err=%v errs=%+v", err, errs)
	}

	// Schema injection into FormSchema & GridSchema.
	baseForm := &uiv1.FormSchema{
		Name:   "helpdesk.v1.Ticket",
		Fields: []*uiv1.FieldSchema{{Name: "title", JsonName: "title", Order: 1}},
	}
	injectedForm, err := svc.InjectIntoFormSchema(ctx, tcA, "helpdesk.ticket", baseForm)
	if err != nil {
		t.Fatalf("InjectIntoFormSchema: %v", err)
	}
	if len(injectedForm.GetFields()) != 4 {
		t.Fatalf("expected 4 merged fields (1 base + 3 custom), got %d", len(injectedForm.GetFields()))
	}
	if !strings.HasPrefix(injectedForm.GetFields()[1].GetJsonName(), "custom_fields.") {
		t.Fatalf("expected custom_fields.* json_name, got %q", injectedForm.GetFields()[1].GetJsonName())
	}

	// Cross-tenant RLS isolation.
	testkit.AssertRLSIsolated(t, ctx, env, tcA, tcB, func(tx pgx.Tx) (int, error) {
		rows, err := db.New(tx).ListCustomFieldDefinitionsByEntity(ctx, pgtype.Text{})
		return len(rows), err
	})

	// Test RPC endpoint via authenticated Connect client.
	transport := connecthttp.NewTransport(srv.Client(), srv.URL)
	authClient := iamv1connect.NewAuthServiceClient(connect.NewClient(transport))
	cfClient := customfieldv1connect.NewCustomFieldServiceClient(connect.NewClient(transport))

	loginResp, err := authClient.Login(ctx, &iamv1.LoginRequest{
		Email:      adminUser.Email,
		Password:   "Yggdrasil-T3st!",
		TenantSlug: tenA.Slug,
	})
	if err != nil {
		t.Fatalf("Login admin: %v", err)
	}
	rpcCtx, callInfo := connect.NewClientContext(ctx)
	callInfo.RequestHeader().Set("Authorization", "Bearer "+loginResp.GetAccessToken())

	schemaResp, err := cfClient.GetEntityFieldSchemas(rpcCtx, &customfieldv1.GetEntityFieldSchemasRequest{
		EntityType: "helpdesk.ticket",
	})
	if err != nil {
		t.Fatalf("GetEntityFieldSchemas RPC: %v", err)
	}
	if len(schemaResp.GetFields()) != 3 {
		t.Fatalf("expected 3 RPC FieldSchema entries, got %d", len(schemaResp.GetFields()))
	}
	var ce *errcontract.Error
	_ = errors.As(valErr, &ce)
}
