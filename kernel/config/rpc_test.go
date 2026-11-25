package config_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	connect "connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	configv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/config/v1"
	"github.com/Setiawan-22/yggdrasil/gen/go/ygg/config/v1/configv1connect"
	"github.com/Setiawan-22/yggdrasil/kernel/config"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/testkit"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/Setiawan-22/yggdrasil/kernel/vault"
	"github.com/google/uuid"
)

func TestConfigRPC_RBACAndSecretNoPlaintextLeak(t *testing.T) {
	ctx := context.Background()
	env := testkit.NewEnv(t)

	var logBuf bytes.Buffer
	logger := obs.NewLogger(&logBuf, slog.LevelInfo)

	cfgSvc, err := config.New(config.ServiceConfig{TxManager: env.TxManager, Logger: logger})
	if err != nil {
		t.Fatalf("config.New: %v", err)
	}
	defer cfgSvc.Close()

	rawKEK := make([]byte, 32)
	for i := range rawKEK {
		rawKEK[i] = byte(i + 1)
	}
	kp, err := vault.NewEnvKeyProvider(1, map[int32][]byte{1: rawKEK})
	if err != nil {
		t.Fatalf("NewEnvKeyProvider: %v", err)
	}
	defer kp.Close()

	vaultSvc, err := vault.New(env.TxManager, kp, logger)
	if err != nil {
		t.Fatalf("vault.New: %v", err)
	}

	handler, err := config.NewRPCHandler(config.RPCHandlerConfig{
		Config: cfgSvc,
		Vault:  vaultSvc,
		Logger: logger,
	})
	if err != nil {
		t.Fatalf("NewRPCHandler: %v", err)
	}

	adminBundle := testkit.SeedTenantBundle(t, ctx, env, "cfgrpcadmin", "admin")
	viewerUser := testkit.CreateUser(t, ctx, env)
	viewerMem := testkit.CreateMembership(t, ctx, env, adminBundle.TxContext, viewerUser.ID, uuid.NullUUID{UUID: adminBundle.Branch.ID, Valid: true}, "agent")
	viewerPrincipal := iam.Principal{
		UserID:        viewerUser.ID,
		TenantID:      adminBundle.Tenant.ID,
		OrgUnitID:     adminBundle.Branch.ID,
		MembershipID:  viewerMem.ID,
		PrincipalType: txmanager.PrincipalUser,
		Roles:         []string{"agent"},
		Authenticated: true,
		AuthMethod:    iam.AuthMethodJWT,
	}

	jwtSecret := []byte("yggdrasil-config-rpc-test-secret-0123456789")
	adminToken := testkit.SignTestJWT(t, adminBundle.Principal, jwtSecret)
	viewerToken := testkit.SignTestJWT(t, viewerPrincipal, jwtSecret)

	srv := connect.NewServer(
		errcontract.NewInterceptor(logger),
		iam.AuthInterceptor(iam.AuthConfig{
			TxManager: env.TxManager,
			JWTSecret: jwtSecret,
			Logger:    logger,
		}),
	)
	mux := http.NewServeMux()
	if err := handler.RegisterRoutes(mux, srv); err != nil {
		t.Fatalf("RegisterRoutes: %v", err)
	}
	connecthttp.Mount(mux, srv)

	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	client := configv1connect.NewConfigServiceClient(connect.NewClient(
		connecthttp.NewTransport(ts.Client(), ts.URL),
	))

	authCall := func(token string) context.Context {
		c, info := connect.NewClientContext(ctx)
		info.RequestHeader().Set("Authorization", "Bearer "+token)
		return c
	}

	flagKey := "feature.rpc_flag_" + testkit.MustUUIDv7(t).String()[:8]

	// Non-admin cannot upsert config or access secrets.
	_, err = client.UpsertConfig(authCall(viewerToken), &configv1.UpsertConfigRequest{
		ConfigKey:     flagKey,
		ValueType:     "bool",
		ValueJson:     "true",
		IsFeatureFlag: true,
	})
	var cErr *connect.Error
	if !errors.As(err, &cErr) || cErr.Code() != connect.CodePermissionDenied {
		t.Fatalf("non-admin UpsertConfig want PermissionDenied, got %v", err)
	}

	_, err = client.ListSecrets(authCall(viewerToken), &configv1.ListSecretsRequest{})
	if !errors.As(err, &cErr) || cErr.Code() != connect.CodePermissionDenied {
		t.Fatalf("non-admin ListSecrets want PermissionDenied, got %v", err)
	}

	// Tenant admin cannot write global_scope configs (requires super_admin/system).
	_, err = client.UpsertConfig(authCall(adminToken), &configv1.UpsertConfigRequest{
		ConfigKey:   flagKey,
		ValueType:   "bool",
		ValueJson:   "true",
		GlobalScope: true,
	})
	if !errors.As(err, &cErr) || cErr.Code() != connect.CodePermissionDenied {
		t.Fatalf("tenant admin global_scope UpsertConfig want PermissionDenied, got %v", err)
	}

	// Tenant admin can upsert tenant config, and non-admin can read ListConfigs.
	upResp, err := client.UpsertConfig(authCall(adminToken), &configv1.UpsertConfigRequest{
		ConfigKey:     flagKey,
		ValueType:     "bool",
		ValueJson:     "true",
		IsFeatureFlag: true,
		Description:   "RPC test flag",
	})
	if err != nil {
		t.Fatalf("admin UpsertConfig: %v", err)
	}
	if upResp.GetItem().GetConfigKey() != flagKey || upResp.GetItem().GetValueJson() != "true" {
		t.Fatalf("unexpected UpsertConfig response: %+v", upResp.GetItem())
	}

	listResp, err := client.ListConfigs(authCall(viewerToken), &configv1.ListConfigsRequest{
		KeyPrefix:        "feature.rpc_flag_",
		FeatureFlagsOnly: true,
	})
	if err != nil {
		t.Fatalf("viewer ListConfigs: %v", err)
	}
	if len(listResp.GetItems()) != 1 || listResp.GetItems()[0].GetConfigKey() != flagKey {
		t.Fatalf("unexpected ListConfigs items: %+v", listResp.GetItems())
	}

	// Admin PutSecret / ListSecrets / DeleteSecret must never expose plaintext in response or logs.
	secretKey := "smtp.rpc_pass." + testkit.MustUUIDv7(t).String()[:8]
	plaintextSecret := "ygg-super-secret-rpc-998877"
	putSecResp, err := client.PutSecret(authCall(adminToken), &configv1.PutSecretRequest{
		SecretKey:   secretKey,
		Plaintext:   plaintextSecret,
		Description: "SMTP credential",
	})
	if err != nil {
		t.Fatalf("PutSecret: %v", err)
	}
	if putSecResp.GetItem().GetMaskedPreview() != "********" || putSecResp.GetItem().GetSecretKey() != secretKey {
		t.Fatalf("unexpected PutSecret metadata: %+v", putSecResp.GetItem())
	}

	listSecResp, err := client.ListSecrets(authCall(adminToken), &configv1.ListSecretsRequest{})
	if err != nil {
		t.Fatalf("ListSecrets: %v", err)
	}
	var found bool
	for _, it := range listSecResp.GetItems() {
		if it.GetSecretKey() == secretKey {
			found = true
			if it.GetMaskedPreview() != "********" {
				t.Fatalf("masked_preview = %q, want ********", it.GetMaskedPreview())
			}
		}
	}
	if !found {
		t.Fatalf("secret %q not found in ListSecrets", secretKey)
	}

	if strings.Contains(logBuf.String(), plaintextSecret) {
		t.Fatalf("plaintext secret leaked in logs: %s", logBuf.String())
	}

	if _, err := client.DeleteSecret(authCall(adminToken), &configv1.DeleteSecretRequest{SecretKey: secretKey}); err != nil {
		t.Fatalf("DeleteSecret: %v", err)
	}
}
