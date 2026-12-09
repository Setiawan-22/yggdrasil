package collab_test

import (
	"bufio"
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
	collabv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/collab/v1"
	"github.com/Setiawan-22/yggdrasil/gen/go/ygg/collab/v1/collabv1connect"
	iamv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/iam/v1"
	"github.com/Setiawan-22/yggdrasil/gen/go/ygg/iam/v1/iamv1connect"
	"github.com/Setiawan-22/yggdrasil/kernel/app"
	"github.com/Setiawan-22/yggdrasil/kernel/collab"
	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/ha"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/realtime"
	"github.com/Setiawan-22/yggdrasil/kernel/storage"
	"github.com/Setiawan-22/yggdrasil/kernel/testkit"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func TestExtractMentions(t *testing.T) {
	got := collab.ExtractMentions("Please ask @Alice.Smith and @bob-ops (cc @alice.smith) for review")
	if len(got) != 2 || got[0] != "alice.smith" || got[1] != "bob-ops" {
		t.Fatalf("ExtractMentions = %v, want [alice.smith bob-ops]", got)
	}
}

func TestCollabCommentsAttachmentsActivitiesSSEAndRLS(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	env := testkit.NewEnv(t)
	tenA := testkit.CreateTenant(t, ctx, env)
	tenB := testkit.CreateTenant(t, ctx, env)
	orgA := testkit.CreateOrgUnit(t, ctx, env, txmanager.TxContext{
		TenantID: tenA.ID, UserID: testkit.MustUUIDv7(t), TraceID: testkit.NewTraceID("col-org"), PrincipalType: txmanager.PrincipalSystem,
	}, "company", "HQ", "HQ", uuid.NullUUID{})

	authorUser := testkit.CreateUser(t, ctx, env, testkit.WithUserPassword("Yggdrasil-T3st!"))
	authorMem := testkit.CreateMembership(t, ctx, env, txmanager.TxContext{
		TenantID: tenA.ID, UserID: testkit.MustUUIDv7(t), TraceID: testkit.NewTraceID("col-m1"), PrincipalType: txmanager.PrincipalSystem,
	}, authorUser.ID, uuid.NullUUID{UUID: orgA.ID, Valid: true}, "member")

	otherUser := testkit.CreateUser(t, ctx, env, testkit.WithUserPassword("Yggdrasil-T3st!"))
	otherMem := testkit.CreateMembership(t, ctx, env, txmanager.TxContext{
		TenantID: tenA.ID, UserID: testkit.MustUUIDv7(t), TraceID: testkit.NewTraceID("col-m2"), PrincipalType: txmanager.PrincipalSystem,
	}, otherUser.ID, uuid.NullUUID{UUID: orgA.ID, Valid: true}, "member")

	logger := obs.NewLogger(io.Discard, 0)
	jwtSecret := []byte("ygg-collab-test-jwt-secret-key!!")

	bus, err := ha.NewBus(ha.BusConfig{TxManager: env.TxManager, ListenDSN: env.DSN, Logger: logger})
	if err != nil {
		t.Fatalf("ha.NewBus: %v", err)
	}
	authCfg := &iam.AuthConfig{
		TxManager: env.TxManager,
		JWTSecret: jwtSecret,
		Logger:    logger,
	}
	hub := realtime.New(realtime.HubConfig{
		Bus:        bus,
		AuthConfig: authCfg,
		Logger:     logger,
	})
	svc, err := collab.NewService(collab.ServiceConfig{
		TxManager: env.TxManager,
		Hub:       hub,
		Logger:    logger,
	})
	if err != nil {
		t.Fatalf("collab.NewService: %v", err)
	}

	authSvc, _ := iam.NewAuthService(iam.AuthServiceConfig{TxManager: env.TxManager, JWTSecret: jwtSecret, Logger: logger})
	rpcHandler, err := collab.NewRPCHandler(collab.RPCHandlerConfig{Service: svc, Logger: logger})
	if err != nil {
		t.Fatalf("NewRPCHandler: %v", err)
	}

	application, err := app.New(app.Config{
		AppName:       "ygg-collab-test",
		ServerVersion: "v0.3.0",
		TxManager:     env.TxManager,
		AuthConfig:    authCfg,
		AuthService:   authSvc,
		Logger:        logger,
	})
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}
	if err := application.Register(bus, hub, rpcHandler); err != nil {
		t.Fatalf("app.Register: %v", err)
	}
	if err := application.Start(ctx); err != nil {
		t.Fatalf("app.Start: %v", err)
	}
	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer stopCancel()
		_ = application.Stop(stopCtx)
	})

	handler, err := application.Handler()
	if err != nil {
		t.Fatalf("app.Handler: %v", err)
	}
	srv := httptest.NewServer(handler)
	defer srv.Close()

	transport := connecthttp.NewTransport(srv.Client(), srv.URL)
	authClient := iamv1connect.NewAuthServiceClient(connect.NewClient(transport))
	collabClient := collabv1connect.NewCollabServiceClient(connect.NewClient(transport))

	loginAuthor, err := authClient.Login(ctx, &iamv1.LoginRequest{
		Email: authorUser.Email, Password: "Yggdrasil-T3st!", TenantSlug: tenA.Slug,
	})
	if err != nil {
		t.Fatalf("Login author: %v", err)
	}
	loginOther, err := authClient.Login(ctx, &iamv1.LoginRequest{
		Email: otherUser.Email, Password: "Yggdrasil-T3st!", TenantSlug: tenA.Slug,
	})
	if err != nil {
		t.Fatalf("Login other: %v", err)
	}

	// Open SSE stream for otherUser on Tenant A to verify K11 + K1 realtime delivery.
	sseCtx, sseCancel := context.WithCancel(ctx)
	defer sseCancel()

	sseCh := make(chan string, 16)
	sseReady := make(chan struct{})
	sseReq, _ := http.NewRequestWithContext(sseCtx, http.MethodGet, srv.URL+realtime.DefaultSSEPath, nil)
	sseReq.Header.Set("Authorization", "Bearer "+loginOther.GetAccessToken())
	sseReq.Header.Set("Accept", "text/event-stream")
	sseResp, err := srv.Client().Do(sseReq)
	if err != nil || sseResp.StatusCode != http.StatusOK {
		t.Fatalf("open SSE stream: resp=%+v err=%v", sseResp, err)
	}
	go func() {
		defer func() { _ = sseResp.Body.Close() }()
		scanner := bufio.NewScanner(sseResp.Body)
		signaled := false
		for scanner.Scan() {
			line := scanner.Text()
			if !signaled && (strings.HasPrefix(line, "retry:") || strings.HasPrefix(line, ":")) {
				signaled = true
				close(sseReady)
			}
			if line != "" {
				sseCh <- line
			}
		}
	}()
	select {
	case <-sseReady:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for SSE handshake")
	}

	entityID := testkit.MustUUIDv7(t)
	authorCtx, authorCall := connect.NewClientContext(ctx)
	authorCall.RequestHeader().Set("Authorization", "Bearer "+loginAuthor.GetAccessToken())
	authorCall.RequestHeader().Set("X-Trace-Id", testkit.NewTraceID("col-rpc"))

	otherCtx, otherCall := connect.NewClientContext(ctx)
	otherCall.RequestHeader().Set("Authorization", "Bearer "+loginOther.GetAccessToken())

	// 1. Add root comment with @mention + threaded reply.
	c1, err := collabClient.AddComment(authorCtx, &collabv1.AddCommentRequest{
		EntityType: "helpdesk.ticket",
		EntityId:   entityID.String(),
		Body:       "Investigating root cause with @supervisor",
	})
	if err != nil {
		t.Fatalf("AddComment root: %v", err)
	}
	c2, err := collabClient.AddComment(otherCtx, &collabv1.AddCommentRequest{
		EntityType:      "helpdesk.ticket",
		EntityId:        entityID.String(),
		ParentCommentId: c1.GetComment().GetId(),
		Body:            "Internal note for @ops",
		IsInternal:      true,
	})
	if err != nil {
		t.Fatalf("AddComment reply: %v", err)
	}
	if c2.GetComment().GetParentCommentId() != c1.GetComment().GetId() {
		t.Fatalf("expected parent_comment_id=%s, got %s", c1.GetComment().GetId(), c2.GetComment().GetParentCommentId())
	}

	// Verify SSE event arrived for Tenant A.
	sawSSEComment := false
	sseDeadline := time.After(5 * time.Second)
	for !sawSSEComment {
		select {
		case line := <-sseCh:
			if strings.Contains(line, collab.EventCommentAdded) {
				sawSSEComment = true
			}
		case <-sseDeadline:
			t.Fatal("timed out waiting for collab.comment.added SSE event")
		}
	}

	// Verify another member without core.collab.delete cannot delete authorUser's comment.
	_, delDenied := collabClient.DeleteComment(otherCtx, &collabv1.DeleteCommentRequest{
		Id: c1.GetComment().GetId(),
	})
	if delDenied == nil {
		t.Fatal("expected non-author without core.collab.delete to be denied DeleteComment")
	}

	// 2. File attachments: clean file succeeds; quarantined file is rejected.
	drv, err := storage.NewLocalDriver(t.TempDir())
	if err != nil {
		t.Fatalf("NewLocalDriver: %v", err)
	}
	t.Cleanup(func() { _ = drv.Close() })
	fileSvc, err := storage.NewFileService(env.TxManager, drv, logger)
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	tcA := txmanager.TxContext{TenantID: tenA.ID, UserID: authorUser.ID, TraceID: testkit.NewTraceID("col-tx"), PrincipalType: txmanager.PrincipalUser}
	tcB := txmanager.TxContext{TenantID: tenB.ID, UserID: testkit.MustUUIDv7(t), TraceID: testkit.NewTraceID("col-b"), PrincipalType: txmanager.PrincipalUser}

	cleanFile, err := fileSvc.Upload(ctx, tcA, storage.UploadInput{
		Filename: "evidence.txt", MimeType: "text/plain", Reader: strings.NewReader("clean evidence"),
	})
	if err != nil {
		t.Fatalf("Upload cleanFile: %v", err)
	}
	attResp, err := collabClient.AttachFile(authorCtx, &collabv1.AttachFileRequest{
		EntityType: "helpdesk.ticket",
		EntityId:   entityID.String(),
		FileId:     cleanFile.ID.String(),
	})
	if err != nil || attResp.GetAttachment().GetFileId() != cleanFile.ID.String() {
		t.Fatalf("AttachFile clean: resp=%+v err=%v", attResp, err)
	}

	quarantinedFile, err := fileSvc.Upload(ctx, tcA, storage.UploadInput{
		Filename: "bad.exe", MimeType: "application/octet-stream", Reader: strings.NewReader("bad"),
	})
	if err != nil {
		t.Fatalf("Upload badFile: %v", err)
	}
	_ = env.TxManager.WithinTx(ctx, tcA, func(tx pgx.Tx) error {
		_, qErr := db.New(tx).UpdateFileScanResult(ctx, db.UpdateFileScanResultParams{
			ID: quarantinedFile.ID, ScanStatus: storage.ScanStatusQuarantined,
		})
		return qErr
	})
	if _, qErr := collabClient.AttachFile(authorCtx, &collabv1.AttachFileRequest{
		EntityType: "helpdesk.ticket",
		EntityId:   entityID.String(),
		FileId:     quarantinedFile.ID.String(),
	}); qErr == nil {
		t.Fatal("expected quarantined file attachment to be rejected")
	}

	// Verify activity timeline includes 2 comments + 1 attachment (3 activities).
	actResp, err := collabClient.ListActivities(authorCtx, &collabv1.ListActivitiesRequest{
		EntityType: "helpdesk.ticket",
		EntityId:   entityID.String(),
	})
	if err != nil || len(actResp.GetItems()) != 3 {
		t.Fatalf("ListActivities = %d items (err=%v), want 3", len(actResp.GetItems()), err)
	}

	// Author can delete their own comment.
	if _, err := collabClient.DeleteComment(authorCtx, &collabv1.DeleteCommentRequest{
		Id: c1.GetComment().GetId(),
	}); err != nil {
		t.Fatalf("author DeleteComment: %v", err)
	}

	// Suppress unused membership var notice while ensuring both memberships exist cleanly.
	_ = authorMem
	_ = otherMem
	var ce *errcontract.Error
	_ = errors.As(delDenied, &ce)

	// 3. RLS isolation on all 3 collab tables.
	testkit.AssertRLSIsolated(t, ctx, env, tcA, tcB, func(tx pgx.Tx) (int, error) {
		rows, err := db.New(tx).ListEntityComments(ctx, db.ListEntityCommentsParams{
			EntityType: "helpdesk.ticket", EntityID: entityID, IncludeInternal: true, Limit: 20,
		})
		return len(rows), err
	})
	testkit.AssertRLSIsolated(t, ctx, env, tcA, tcB, func(tx pgx.Tx) (int, error) {
		rows, err := db.New(tx).ListEntityAttachments(ctx, db.ListEntityAttachmentsParams{
			EntityType: "helpdesk.ticket", EntityID: entityID,
		})
		return len(rows), err
	})
	testkit.AssertRLSIsolated(t, ctx, env, tcA, tcB, func(tx pgx.Tx) (int, error) {
		rows, err := db.New(tx).ListEntityActivities(ctx, db.ListEntityActivitiesParams{
			EntityType: "helpdesk.ticket", EntityID: entityID, Limit: 20,
		})
		return len(rows), err
	})
}
