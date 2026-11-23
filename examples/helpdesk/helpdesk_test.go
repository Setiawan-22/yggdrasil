package helpdesk_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"net"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	connect "connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"connectrpc.com/connect/v2/connectproto"
	"github.com/Setiawan-22/yggdrasil/examples/helpdesk"
	helpdeskdb "github.com/Setiawan-22/yggdrasil/examples/helpdesk/db"
	helpdeskv1 "github.com/Setiawan-22/yggdrasil/gen/go/helpdesk/v1"
	"github.com/Setiawan-22/yggdrasil/gen/go/helpdesk/v1/helpdeskv1connect"
	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	iamv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/iam/v1"
	"github.com/Setiawan-22/yggdrasil/gen/go/ygg/iam/v1/iamv1connect"
	queryv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/query/v1"
	"github.com/Setiawan-22/yggdrasil/kernel/app"
	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/jobs"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/outbox"
	"github.com/Setiawan-22/yggdrasil/kernel/refregistry"
	"github.com/Setiawan-22/yggdrasil/kernel/sequence"
	"github.com/Setiawan-22/yggdrasil/kernel/storage"
	"github.com/Setiawan-22/yggdrasil/kernel/testkit"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/Setiawan-22/yggdrasil/kernel/uischema"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/riverqueue/river"
)

var testJWTSecret = []byte("helpdesk-integration-test-jwt-secret-32b!")

type helpdeskHarness struct {
	env          *testkit.Env
	app          *app.App
	server       *httptest.Server
	authClient   iamv1connect.AuthServiceClient
	ticketClient helpdeskv1connect.TicketServiceClient
	refSvc       *refregistry.Service
	jobSvc       *jobs.Service
	storageDir   string
	driver       *storage.LocalDriver
}

func newHelpdeskHarness(t *testing.T, smtpAddr string, startWorkers bool) *helpdeskHarness {
	t.Helper()

	env := testkit.NewEnv(t, testkit.WithMaxConns(12))
	cedarEng, err := helpdesk.NewCedarEngine()
	if err != nil {
		t.Fatalf("helpdesk.NewCedarEngine: %v", err)
	}

	seqSvc, err := sequence.New(env.TxManager)
	if err != nil {
		t.Fatalf("sequence.New: %v", err)
	}
	refSvc, err := refregistry.New(env.TxManager)
	if err != nil {
		t.Fatalf("refregistry.New: %v", err)
	}

	storageDir := t.TempDir()
	driver, err := storage.NewLocalDriver(storageDir)
	if err != nil {
		t.Fatalf("storage.NewLocalDriver: %v", err)
	}
	t.Cleanup(func() {
		_ = driver.Close()
	})
	fileSvc, err := storage.NewFileService(env.TxManager, driver, env.Logger)
	if err != nil {
		t.Fatalf("storage.NewFileService: %v", err)
	}

	jobCfg := jobs.Config{
		Pool: env.Pool,
		Queues: map[string]river.QueueConfig{
			helpdesk.QueueHelpdesk: {MaxWorkers: 2},
		},
		Logger:            env.Logger,
		FetchCooldown:     20 * time.Millisecond,
		FetchPollInterval: 50 * time.Millisecond,
		TestOnly:          true,
	}
	jobSvc, err := jobs.New(jobCfg)
	if err != nil {
		t.Fatalf("jobs.New: %v", err)
	}

	var disp *outbox.Dispatcher
	if startWorkers {
		worker := helpdesk.NewTicketCreatedNotifyWorker(helpdesk.NotifierConfig{
			SMTPAddr: smtpAddr,
			FromAddr: "helpdesk-test@yggdrasil.local",
			Logger:   env.Logger,
		})
		if err := jobs.RegisterWorker(jobSvc, worker); err != nil {
			t.Fatalf("jobs.RegisterWorker: %v", err)
		}
		disp, err = outbox.NewDispatcher(outbox.DispatcherConfig{
			TxManager:    env.TxManager,
			ListenDSN:    env.DSN,
			TopicPrefix:  "helpdesk.ticket.",
			PollInterval: 50 * time.Millisecond,
			BatchSize:    25,
			Logger:       env.Logger,
		})
		if err != nil {
			t.Fatalf("outbox.NewDispatcher: %v", err)
		}
		if err := helpdesk.RegisterOutboxHandlers(disp, env.Logger); err != nil {
			t.Fatalf("helpdesk.RegisterOutboxHandlers: %v", err)
		}
	}

	svc, err := helpdesk.NewService(helpdesk.ServiceConfig{
		TxManager:   env.TxManager,
		Cedar:       cedarEng,
		Sequence:    seqSvc,
		RefRegistry: refSvc,
		FileService: fileSvc,
		Jobs:        jobSvc,
		Logger:      env.Logger,
	})
	if err != nil {
		t.Fatalf("helpdesk.NewService: %v", err)
	}

	schemas := uischema.NewRegistry()
	mod, err := helpdesk.NewModule(svc, schemas)
	if err != nil {
		t.Fatalf("helpdesk.NewModule: %v", err)
	}

	authSvc, err := iam.NewAuthService(iam.AuthServiceConfig{
		TxManager: env.TxManager,
		Cedar:     cedarEng,
		JWTSecret: testJWTSecret,
		Logger:    env.Logger,
	})
	if err != nil {
		t.Fatalf("iam.NewAuthService: %v", err)
	}

	application, err := app.New(app.Config{
		AppName:       "helpdesk-test",
		ServerVersion: "0.1.0-test",
		TxManager:     env.TxManager,
		Cedar:         cedarEng,
		AuthConfig: &iam.AuthConfig{
			TxManager: env.TxManager,
			JWTSecret: testJWTSecret,
			Logger:    env.Logger,
		},
		AuthService:    authSvc,
		SchemaRegistry: schemas,
		NavItems:       helpdesk.DefaultNavItems(),
		ActionProbes:   helpdesk.ActionProbes(),
		Logger:         env.Logger,
	})
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}

	if startWorkers {
		if err := application.Register(disp, jobSvc, mod); err != nil {
			t.Fatalf("application.Register(workers): %v", err)
		}
		if err := application.Start(context.Background()); err != nil {
			t.Fatalf("application.Start: %v", err)
		}
		t.Cleanup(func() {
			stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := application.Stop(stopCtx); err != nil {
				t.Errorf("application.Stop: %v", err)
			}
		})
	} else {
		if err := application.Register(mod); err != nil {
			t.Fatalf("application.Register: %v", err)
		}
	}

	handler, err := application.Handler()
	if err != nil {
		t.Fatalf("application.Handler: %v", err)
	}
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	transport := connecthttp.NewTransport(srv.Client(), srv.URL)
	return &helpdeskHarness{
		env:          env,
		app:          application,
		server:       srv,
		authClient:   iamv1connect.NewAuthServiceClient(connect.NewClient(transport)),
		ticketClient: helpdeskv1connect.NewTicketServiceClient(connect.NewClient(transport)),
		refSvc:       refSvc,
		jobSvc:       jobSvc,
		storageDir:   storageDir,
		driver:       driver,
	}
}

func authedCtx(ctx context.Context, token, traceID string) context.Context {
	callCtx, callInfo := connect.NewClientContext(ctx)
	callInfo.RequestHeader().Set("Authorization", "Bearer "+token)
	if traceID != "" {
		callInfo.RequestHeader().Set(obs.TraceIDHeader, traceID)
	}
	return callCtx
}

func loginTestUser(t *testing.T, ctx context.Context, authClient iamv1connect.AuthServiceClient, email, password, tenantSlug string) string {
	t.Helper()
	resp, err := authClient.Login(ctx, &iamv1.LoginRequest{
		Email:      email,
		Password:   password,
		TenantSlug: tenantSlug,
	})
	if err != nil {
		t.Fatalf("Login(%s, %s): %v", email, tenantSlug, err)
	}
	if resp.GetAccessToken() == "" {
		t.Fatalf("Login(%s) returned empty access token", email)
	}
	return resp.GetAccessToken()
}

func assertConnectDetailCode(t *testing.T, err error, wantConnect connect.Code, wantDetailCode string) *errv1.ErrorDetail {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error (%v / %q), got nil", wantConnect, wantDetailCode)
	}
	var cErr *connect.Error
	if !errors.As(err, &cErr) {
		t.Fatalf("expected *connect.Error, got %T: %v", err, err)
	}
	if cErr.Code() != wantConnect {
		t.Fatalf("connect code = %v, want %v (err=%v)", cErr.Code(), wantConnect, err)
	}
	var detail *errv1.ErrorDetail
	for _, d := range cErr.Details() {
		if msg, uErr := connectproto.UnmarshalErrorDetail(d); uErr == nil {
			if ed, ok := msg.(*errv1.ErrorDetail); ok {
				detail = ed
				break
			}
		}
	}
	if detail == nil {
		t.Fatalf("missing ygg.err.v1.ErrorDetail in connect error: %v", err)
	}
	if detail.GetCode() != wantDetailCode {
		t.Fatalf("ErrorDetail.Code = %q, want %q (detail=%+v)", detail.GetCode(), wantDetailCode, detail)
	}
	return detail
}

func TestNoInternalEngineImports(t *testing.T) {
	fset := token.NewFileSet()
	checked := 0

	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		name := d.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse imports in %s: %v", path, err)
		}
		checked++
		for _, imp := range file.Imports {
			importPath, unqErr := strconv.Unquote(imp.Path.Value)
			if unqErr != nil {
				t.Fatalf("unquote import %s in %s: %v", imp.Path.Value, path, unqErr)
			}
			if importPath == "internal" ||
				strings.HasPrefix(importPath, "internal/") ||
				strings.Contains(importPath, "/internal") {
				t.Errorf("file %s imports forbidden internal package %q", path, importPath)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk examples/helpdesk: %v", err)
	}
	if checked == 0 {
		t.Fatal("expected at least 1 non-test Go file in examples/helpdesk")
	}
}

func TestHelpdeskRLSAndCedarIsolation(t *testing.T) {
	ctx := context.Background()
	h := newHelpdeskHarness(t, "", false)

	const pass = "Helpdesk-Test!2026"

	// Tenant A with two branches (ouA1, ouA2) + Agent (ouA1) + Supervisor.
	tA := testkit.CreateTenant(t, ctx, h.env, testkit.WithTenantName("Tenant Alpha"))
	sysA := txmanager.TxContext{
		TenantID:      tA.ID,
		UserID:        testkit.MustUUIDv7(t),
		TraceID:       testkit.NewTraceID("hd-ta"),
		PrincipalType: txmanager.PrincipalSystem,
	}
	coA := testkit.CreateOrgUnit(t, ctx, h.env, sysA, "company", "CO_A", "Company A", uuid.NullUUID{})
	ouA1 := testkit.CreateOrgUnit(t, ctx, h.env, sysA, "branch", "BR_A1", "Branch A1", uuid.NullUUID{UUID: coA.ID, Valid: true})
	ouA2 := testkit.CreateOrgUnit(t, ctx, h.env, sysA, "branch", "BR_A2", "Branch A2", uuid.NullUUID{UUID: coA.ID, Valid: true})

	agentA1User := testkit.CreateUser(t, ctx, h.env, testkit.WithUserPassword(pass))
	supervisorAUser := testkit.CreateUser(t, ctx, h.env, testkit.WithUserPassword(pass))
	testkit.CreateMembership(t, ctx, h.env, sysA, agentA1User.ID, uuid.NullUUID{UUID: ouA1.ID, Valid: true}, "agent")
	testkit.CreateMembership(t, ctx, h.env, sysA, supervisorAUser.ID, uuid.NullUUID{UUID: ouA1.ID, Valid: true}, "supervisor")

	// Tenant B with branch ouB1 + Agent.
	tB := testkit.CreateTenant(t, ctx, h.env, testkit.WithTenantName("Tenant Beta"))
	sysB := txmanager.TxContext{
		TenantID:      tB.ID,
		UserID:        testkit.MustUUIDv7(t),
		TraceID:       testkit.NewTraceID("hd-tb"),
		PrincipalType: txmanager.PrincipalSystem,
	}
	coB := testkit.CreateOrgUnit(t, ctx, h.env, sysB, "company", "CO_B", "Company B", uuid.NullUUID{})
	ouB1 := testkit.CreateOrgUnit(t, ctx, h.env, sysB, "branch", "BR_B1", "Branch B1", uuid.NullUUID{UUID: coB.ID, Valid: true})

	agentB1User := testkit.CreateUser(t, ctx, h.env, testkit.WithUserPassword(pass))
	testkit.CreateMembership(t, ctx, h.env, sysB, agentB1User.ID, uuid.NullUUID{UUID: ouB1.ID, Valid: true}, "agent")

	tokAgentA1 := loginTestUser(t, ctx, h.authClient, agentA1User.Email, pass, tA.Slug)
	tokSupervisorA := loginTestUser(t, ctx, h.authClient, supervisorAUser.Email, pass, tA.Slug)
	tokAgentB1 := loginTestUser(t, ctx, h.authClient, agentB1User.Email, pass, tB.Slug)

	// 1. Unauthenticated access must fail closed.
	_, unauthErr := h.ticketClient.ListTickets(ctx, &helpdeskv1.ListTicketsRequest{})
	assertConnectDetailCode(t, unauthErr, connect.CodeUnauthenticated, "UNAUTHENTICATED")

	// 2. Agent in (tA, ouA1) CAN Create, List, Get, Update, AddComment, UploadAttachment on ouA1.
	createA1, err := h.ticketClient.CreateTicket(authedCtx(ctx, tokAgentA1, ""), &helpdeskv1.CreateTicketRequest{
		Title:         "Branch A1 Router Down",
		Description:   "Packet loss on switch",
		Status:        helpdeskv1.TicketStatus_TICKET_STATUS_OPEN,
		Priority:      2,
		EstimatedCost: "150000.00",
		CurrencyCode:  "IDR",
	})
	if err != nil {
		t.Fatalf("agentA1 CreateTicket(ouA1): %v", err)
	}
	tktA1 := createA1.GetTicket()
	if tktA1.GetOrgUnitId() != ouA1.ID.String() {
		t.Fatalf("created ticket org_unit_id = %s, want %s", tktA1.GetOrgUnitId(), ouA1.ID)
	}

	if _, err := h.ticketClient.GetTicket(authedCtx(ctx, tokAgentA1, ""), &helpdeskv1.GetTicketRequest{Id: tktA1.GetId()}); err != nil {
		t.Fatalf("agentA1 GetTicket(ouA1): %v", err)
	}
	updA1, err := h.ticketClient.UpdateTicket(authedCtx(ctx, tokAgentA1, ""), &helpdeskv1.UpdateTicketRequest{
		Id:            tktA1.GetId(),
		Version:       tktA1.GetVersion(),
		Title:         "Branch A1 Router Down (Investigating)",
		Description:   "Checking uplink",
		Status:        helpdeskv1.TicketStatus_TICKET_STATUS_IN_PROGRESS,
		Priority:      2,
		EstimatedCost: "150000.00",
		CurrencyCode:  "IDR",
	})
	if err != nil {
		t.Fatalf("agentA1 UpdateTicket(ouA1): %v", err)
	}
	tktA1 = updA1.GetTicket()

	if _, err := h.ticketClient.AddComment(authedCtx(ctx, tokAgentA1, ""), &helpdeskv1.AddCommentRequest{
		TicketId: tktA1.GetId(),
		Body:     "Replacing SFP transceiver",
	}); err != nil {
		t.Fatalf("agentA1 AddComment(ouA1): %v", err)
	}
	attA1, err := h.ticketClient.UploadAttachment(authedCtx(ctx, tokAgentA1, ""), &helpdeskv1.UploadAttachmentRequest{
		TicketId: tktA1.GetId(),
		Filename: "trace.txt",
		MimeType: "text/plain",
		Content:  []byte("icmp timeout log"),
	})
	if err != nil {
		t.Fatalf("agentA1 UploadAttachment(ouA1): %v", err)
	}
	tktA1 = attA1.GetTicket()

	// Supervisor creates a ticket in ouA2, and Agent B creates a ticket in ouB1.
	createA2, err := h.ticketClient.CreateTicket(authedCtx(ctx, tokSupervisorA, ""), &helpdeskv1.CreateTicketRequest{
		Title:         "Branch A2 UPS Battery",
		Status:        helpdeskv1.TicketStatus_TICKET_STATUS_OPEN,
		Priority:      1,
		EstimatedCost: "500000.00",
		CurrencyCode:  "IDR",
		OrgUnitId:     ouA2.ID.String(),
	})
	if err != nil {
		t.Fatalf("supervisorA CreateTicket(ouA2): %v", err)
	}
	tktA2 := createA2.GetTicket()

	createB1, err := h.ticketClient.CreateTicket(authedCtx(ctx, tokAgentB1, ""), &helpdeskv1.CreateTicketRequest{
		Title:         "Tenant B Firewall Ticket",
		Status:        helpdeskv1.TicketStatus_TICKET_STATUS_OPEN,
		Priority:      3,
		EstimatedCost: "250.00",
		CurrencyCode:  "USD",
	})
	if err != nil {
		t.Fatalf("agentB1 CreateTicket(ouB1): %v", err)
	}
	tktB1 := createB1.GetTicket()

	// 3. Database RLS verification via testkit.AssertRLSIsolated.
	tktA1UUID := uuid.MustParse(tktA1.GetId())
	testkit.AssertRLSIsolated(t, ctx, h.env, sysA, sysB, func(tx pgx.Tx) (int, error) {
		var cnt int
		err := tx.QueryRow(ctx,
			`SELECT count(*) FROM app_helpdesk.tickets WHERE id = $1 AND deleted_at IS NULL`,
			tktA1UUID,
		).Scan(&cnt)
		return cnt, err
	})

	// 4. Agent (tA, ouA1) ListTickets sees ONLY ouA1 tickets.
	listAgentA1, err := h.ticketClient.ListTickets(authedCtx(ctx, tokAgentA1, ""), &helpdeskv1.ListTicketsRequest{})
	if err != nil {
		t.Fatalf("agentA1 ListTickets: %v", err)
	}
	seenA1 := make(map[string]bool)
	for _, tk := range listAgentA1.GetTickets() {
		seenA1[tk.GetId()] = true
		if tk.GetOrgUnitId() != ouA1.ID.String() {
			t.Fatalf("agentA1 saw non-ouA1 ticket %s (org_unit=%s)", tk.GetId(), tk.GetOrgUnitId())
		}
	}
	if !seenA1[tktA1.GetId()] || seenA1[tktA2.GetId()] || seenA1[tktB1.GetId()] {
		t.Fatalf("unexpected agentA1 list visibility: %v", seenA1)
	}

	// 5. Agent (tA, ouA1) denied on ouA2 operations and DeleteTicket on ouA1.
	_, err = h.ticketClient.CreateTicket(authedCtx(ctx, tokAgentA1, ""), &helpdeskv1.CreateTicketRequest{
		Title:        "Cross-branch creation attempt",
		Status:       helpdeskv1.TicketStatus_TICKET_STATUS_OPEN,
		Priority:     3,
		CurrencyCode: "IDR",
		OrgUnitId:    ouA2.ID.String(),
	})
	assertConnectDetailCode(t, err, connect.CodePermissionDenied, "PERMISSION_DENIED")

	_, err = h.ticketClient.GetTicket(authedCtx(ctx, tokAgentA1, ""), &helpdeskv1.GetTicketRequest{Id: tktA2.GetId()})
	assertConnectDetailCode(t, err, connect.CodePermissionDenied, "PERMISSION_DENIED")

	_, err = h.ticketClient.UpdateTicket(authedCtx(ctx, tokAgentA1, ""), &helpdeskv1.UpdateTicketRequest{
		Id:           tktA2.GetId(),
		Version:      tktA2.GetVersion(),
		Title:        "Tamper A2",
		Status:       helpdeskv1.TicketStatus_TICKET_STATUS_CLOSED,
		Priority:     4,
		CurrencyCode: "IDR",
	})
	assertConnectDetailCode(t, err, connect.CodePermissionDenied, "PERMISSION_DENIED")

	_, err = h.ticketClient.AddComment(authedCtx(ctx, tokAgentA1, ""), &helpdeskv1.AddCommentRequest{
		TicketId: tktA2.GetId(),
		Body:     "Unauthorized comment",
	})
	assertConnectDetailCode(t, err, connect.CodePermissionDenied, "PERMISSION_DENIED")

	_, err = h.ticketClient.UploadAttachment(authedCtx(ctx, tokAgentA1, ""), &helpdeskv1.UploadAttachmentRequest{
		TicketId: tktA2.GetId(),
		Filename: "unauth.txt",
		MimeType: "text/plain",
		Content:  []byte("no access"),
	})
	assertConnectDetailCode(t, err, connect.CodePermissionDenied, "PERMISSION_DENIED")

	_, err = h.ticketClient.DeleteTicket(authedCtx(ctx, tokAgentA1, ""), &helpdeskv1.DeleteTicketRequest{Id: tktA1.GetId()})
	assertConnectDetailCode(t, err, connect.CodePermissionDenied, "PERMISSION_DENIED")

	// 6. Cross-tenant token (tB, ouB1) fails closed with CodeNotFound on tA ticket IDs and sees 0 tA tickets.
	_, err = h.ticketClient.GetTicket(authedCtx(ctx, tokAgentB1, ""), &helpdeskv1.GetTicketRequest{Id: tktA1.GetId()})
	assertConnectDetailCode(t, err, connect.CodeNotFound, "NOT_FOUND")

	_, err = h.ticketClient.UpdateTicket(authedCtx(ctx, tokAgentB1, ""), &helpdeskv1.UpdateTicketRequest{
		Id:           tktA1.GetId(),
		Version:      tktA1.GetVersion(),
		Title:        "Cross-tenant tamper",
		Status:       helpdeskv1.TicketStatus_TICKET_STATUS_CLOSED,
		Priority:     1,
		CurrencyCode: "IDR",
	})
	assertConnectDetailCode(t, err, connect.CodeNotFound, "NOT_FOUND")

	_, err = h.ticketClient.DeleteTicket(authedCtx(ctx, tokAgentB1, ""), &helpdeskv1.DeleteTicketRequest{Id: tktA1.GetId()})
	assertConnectDetailCode(t, err, connect.CodeNotFound, "NOT_FOUND")

	listB1, err := h.ticketClient.ListTickets(authedCtx(ctx, tokAgentB1, ""), &helpdeskv1.ListTicketsRequest{})
	if err != nil {
		t.Fatalf("agentB1 ListTickets: %v", err)
	}
	for _, tk := range listB1.GetTickets() {
		if tk.GetId() == tktA1.GetId() || tk.GetId() == tktA2.GetId() {
			t.Fatalf("cross-tenant leak in agentB1 ListTickets: saw %s", tk.GetId())
		}
	}

	// 7. Supervisor in tA sees BOTH ouA1 and ouA2, can update/delete both, and never sees tB tickets.
	listSupA, err := h.ticketClient.ListTickets(authedCtx(ctx, tokSupervisorA, ""), &helpdeskv1.ListTicketsRequest{})
	if err != nil {
		t.Fatalf("supervisorA ListTickets: %v", err)
	}
	seenSup := make(map[string]bool)
	for _, tk := range listSupA.GetTickets() {
		seenSup[tk.GetId()] = true
		if tk.GetId() == tktB1.GetId() {
			t.Fatalf("supervisorA saw Tenant B ticket %s", tk.GetId())
		}
	}
	if !seenSup[tktA1.GetId()] || !seenSup[tktA2.GetId()] {
		t.Fatalf("supervisorA expected both ouA1 (%s) and ouA2 (%s), got %v", tktA1.GetId(), tktA2.GetId(), seenSup)
	}

	if _, err := h.ticketClient.UpdateTicket(authedCtx(ctx, tokSupervisorA, ""), &helpdeskv1.UpdateTicketRequest{
		Id:            tktA1.GetId(),
		Version:       tktA1.GetVersion(),
		Title:         "Supervisor Updated A1",
		Status:        helpdeskv1.TicketStatus_TICKET_STATUS_RESOLVED,
		Priority:      2,
		EstimatedCost: "150000.00",
		CurrencyCode:  "IDR",
	}); err != nil {
		t.Fatalf("supervisorA UpdateTicket(ouA1): %v", err)
	}
	if _, err := h.ticketClient.UpdateTicket(authedCtx(ctx, tokSupervisorA, ""), &helpdeskv1.UpdateTicketRequest{
		Id:            tktA2.GetId(),
		Version:       tktA2.GetVersion(),
		Title:         "Supervisor Updated A2",
		Status:        helpdeskv1.TicketStatus_TICKET_STATUS_RESOLVED,
		Priority:      1,
		EstimatedCost: "500000.00",
		CurrencyCode:  "IDR",
	}); err != nil {
		t.Fatalf("supervisorA UpdateTicket(ouA2): %v", err)
	}

	delA1, err := h.ticketClient.DeleteTicket(authedCtx(ctx, tokSupervisorA, ""), &helpdeskv1.DeleteTicketRequest{Id: tktA1.GetId()})
	if err != nil || !delA1.GetDeleted() {
		t.Fatalf("supervisorA DeleteTicket(ouA1): resp=%+v err=%v", delA1, err)
	}
	delA2, err := h.ticketClient.DeleteTicket(authedCtx(ctx, tokSupervisorA, ""), &helpdeskv1.DeleteTicketRequest{Id: tktA2.GetId()})
	if err != nil || !delA2.GetDeleted() {
		t.Fatalf("supervisorA DeleteTicket(ouA2): resp=%+v err=%v", delA2, err)
	}

	// 8. Branch isolation for ListBranches, SwitchTenantBranch, and GetQueueSummary.
	agentBranches, err := h.ticketClient.ListBranches(authedCtx(ctx, tokAgentA1, ""), &helpdeskv1.ListBranchesRequest{})
	if err != nil {
		t.Fatalf("agentA1 ListBranches: %v", err)
	}
	if len(agentBranches.GetBranches()) != 1 || agentBranches.GetBranches()[0].GetId() != ouA1.ID.String() {
		t.Fatalf("agentA1 ListBranches = %+v, want only %s", agentBranches.GetBranches(), ouA1.ID)
	}

	supBranches, err := h.ticketClient.ListBranches(authedCtx(ctx, tokSupervisorA, ""), &helpdeskv1.ListBranchesRequest{})
	if err != nil {
		t.Fatalf("supervisorA ListBranches: %v", err)
	}
	if len(supBranches.GetBranches()) != 3 {
		t.Fatalf("supervisorA ListBranches count = %d, want 3 (coA, ouA1, ouA2)", len(supBranches.GetBranches()))
	}

	_, err = h.authClient.SwitchTenantBranch(authedCtx(ctx, tokAgentA1, ""), &iamv1.SwitchTenantBranchRequest{
		TenantId:  tA.ID.String(),
		OrgUnitId: ouA2.ID.String(),
	})
	assertConnectDetailCode(t, err, connect.CodePermissionDenied, "PERMISSION_DENIED")

	// Supervisor switching to branch ouA2 scopes GetQueueSummary to ouA2; switching to company coA summarizes all branches.
	if _, err := h.ticketClient.CreateTicket(authedCtx(ctx, tokAgentA1, ""), &helpdeskv1.CreateTicketRequest{
		Title:         "Post-Delete Summary A1",
		Status:        helpdeskv1.TicketStatus_TICKET_STATUS_OPEN,
		Priority:      2,
		EstimatedCost: "10000.00",
		CurrencyCode:  "IDR",
	}); err != nil {
		t.Fatalf("agentA1 CreateTicket for summary: %v", err)
	}
	if _, err := h.ticketClient.CreateTicket(authedCtx(ctx, tokSupervisorA, ""), &helpdeskv1.CreateTicketRequest{
		Title:         "Post-Delete Summary A2",
		Status:        helpdeskv1.TicketStatus_TICKET_STATUS_IN_PROGRESS,
		Priority:      2,
		EstimatedCost: "20000.00",
		CurrencyCode:  "IDR",
		OrgUnitId:     ouA2.ID.String(),
	}); err != nil {
		t.Fatalf("supervisorA CreateTicket(ouA2) for summary: %v", err)
	}

	swBranch, err := h.authClient.SwitchTenantBranch(authedCtx(ctx, tokSupervisorA, ""), &iamv1.SwitchTenantBranchRequest{
		TenantId:  tA.ID.String(),
		OrgUnitId: ouA2.ID.String(),
	})
	if err != nil {
		t.Fatalf("supervisorA SwitchTenantBranch(ouA2): %v", err)
	}
	sumBranch, err := h.ticketClient.GetQueueSummary(authedCtx(ctx, swBranch.GetAccessToken(), ""), &helpdeskv1.GetQueueSummaryRequest{})
	if err != nil {
		t.Fatalf("supervisorA GetQueueSummary(ouA2): %v", err)
	}
	if sumBranch.GetTotalCount() != 1 || sumBranch.GetInProgressCount() != 1 {
		t.Fatalf("branch-scoped GetQueueSummary(ouA2) = %+v, want total=1 in_progress=1", sumBranch)
	}

	swCompany, err := h.authClient.SwitchTenantBranch(authedCtx(ctx, swBranch.GetAccessToken(), ""), &iamv1.SwitchTenantBranchRequest{
		TenantId:  tA.ID.String(),
		OrgUnitId: coA.ID.String(),
	})
	if err != nil {
		t.Fatalf("supervisorA SwitchTenantBranch(coA): %v", err)
	}
	sumCompany, err := h.ticketClient.GetQueueSummary(authedCtx(ctx, swCompany.GetAccessToken(), ""), &helpdeskv1.GetQueueSummaryRequest{})
	if err != nil {
		t.Fatalf("supervisorA GetQueueSummary(coA): %v", err)
	}
	if sumCompany.GetTotalCount() != 2 || sumCompany.GetOpenCount() != 1 || sumCompany.GetInProgressCount() != 1 {
		t.Fatalf("company-scoped GetQueueSummary(coA) = %+v, want total=2 open=1 in_progress=1", sumCompany)
	}
}

func TestHelpdeskAuditAndPasswordRedaction(t *testing.T) {
	ctx := context.Background()
	h := newHelpdeskHarness(t, "", false)

	bundle := testkit.SeedTenantBundle(t, ctx, h.env, "hd-aud", "supervisor")
	tok := loginTestUser(t, ctx, h.authClient, bundle.User.Email, bundle.Password, bundle.Tenant.Slug)

	createTrace := testkit.NewTraceID("hd-aud-cr")
	crResp, err := h.ticketClient.CreateTicket(authedCtx(ctx, tok, createTrace), &helpdeskv1.CreateTicketRequest{
		Title:         "Audit Log Ticket",
		Description:   "Initial description",
		Status:        helpdeskv1.TicketStatus_TICKET_STATUS_OPEN,
		Priority:      2,
		EstimatedCost: "75000.00",
		CurrencyCode:  "IDR",
	})
	if err != nil {
		t.Fatalf("CreateTicket: %v", err)
	}
	ticketID := uuid.MustParse(crResp.GetTicket().GetId())

	insAudit := testkit.AssertAuditLogged(t, ctx, h.env, createTrace, "app_helpdesk", "tickets", "INSERT", ticketID)
	if !insAudit.TenantID.Valid || insAudit.TenantID.UUID != bundle.Tenant.ID {
		t.Fatalf("INSERT audit tenant_id = %+v, want %s", insAudit.TenantID, bundle.Tenant.ID)
	}

	updateTrace := testkit.NewTraceID("hd-aud-up")
	if _, err := h.ticketClient.UpdateTicket(authedCtx(ctx, tok, updateTrace), &helpdeskv1.UpdateTicketRequest{
		Id:            crResp.GetTicket().GetId(),
		Version:       crResp.GetTicket().GetVersion(),
		Title:         "Audit Log Ticket Updated",
		Description:   "Updated description",
		Status:        helpdeskv1.TicketStatus_TICKET_STATUS_IN_PROGRESS,
		Priority:      1,
		EstimatedCost: "90000.00",
		CurrencyCode:  "IDR",
	}); err != nil {
		t.Fatalf("UpdateTicket: %v", err)
	}

	updAudit := testkit.AssertAuditLogged(t, ctx, h.env, updateTrace, "app_helpdesk", "tickets", "UPDATE", ticketID)
	if !updAudit.TenantID.Valid || updAudit.TenantID.UUID != bundle.Tenant.ID {
		t.Fatalf("UPDATE audit tenant_id = %+v, want %s", updAudit.TenantID, bundle.Tenant.ID)
	}

	// Password update audit redaction check on core.users.
	pwUser := testkit.CreateUser(t, ctx, h.env, testkit.WithUserPassword("OldSecret!111"))
	newHash, err := iam.HashPassword("NewSecret!222")
	if err != nil {
		t.Fatalf("iam.HashPassword: %v", err)
	}
	pwTrace := testkit.NewTraceID("hd-pw-red")
	if err := h.env.TxManager.WithinSystemTx(ctx, pwTrace, pwUser.ID, func(tx pgx.Tx) error {
		_, err := db.New(tx).UpdateUserPasswordHash(ctx, db.UpdateUserPasswordHashParams{
			ID:           pwUser.ID,
			PasswordHash: newHash,
			Version:      pwUser.Version,
		})
		return err
	}); err != nil {
		t.Fatalf("UpdateUserPasswordHash: %v", err)
	}

	pwAudit := testkit.AssertAuditLogged(t, ctx, h.env, pwTrace, "core", "users", "UPDATE", pwUser.ID)
	var oldMap, newMap map[string]any
	if err := json.Unmarshal(pwAudit.OldData, &oldMap); err != nil {
		t.Fatalf("unmarshal old_data: %v", err)
	}
	if err := json.Unmarshal(pwAudit.NewData, &newMap); err != nil {
		t.Fatalf("unmarshal new_data: %v", err)
	}
	if _, leaked := oldMap["password_hash"]; leaked {
		t.Fatalf("password_hash leaked in old_data: %s", string(pwAudit.OldData))
	}
	if _, leaked := newMap["password_hash"]; leaked {
		t.Fatalf("password_hash leaked in new_data: %s", string(pwAudit.NewData))
	}
}

func TestHelpdeskOutboxRiverSMTPAtomic(t *testing.T) {
	ctx := context.Background()

	smtpSrv := startEphemeralSMTPServer(t)
	h := newHelpdeskHarness(t, smtpSrv.addr, true)

	bundle := testkit.SeedTenantBundle(t, ctx, h.env, "hd-smtp", "supervisor")
	tok := loginTestUser(t, ctx, h.authClient, bundle.User.Email, bundle.Password, bundle.Tenant.Slug)

	// 1. Rollback atomicity: DB ticket insert + outbox.PublishTx + jobs.EnqueueTx rolled back together.
	rbTicketID := testkit.MustUUIDv7(t)
	rbTicketNo := "TKT-RB-" + strings.ReplaceAll(rbTicketID.String()[24:], "-", "")
	rbIdemKey := "rb-" + rbTicketID.String()
	rbTrace := testkit.NewTraceID("hd-rb")
	sentinelErr := errors.New("intentional rollback failure")

	tcRB := bundle.TxContext
	tcRB.TraceID = rbTrace
	var rbJobID int64
	err := h.env.TxManager.WithinTx(ctx, tcRB, func(tx pgx.Tx) error {
		if _, err := helpdeskdb.New(tx).InsertTicket(ctx, helpdeskdb.InsertTicketParams{
			ID:                    rbTicketID,
			TenantID:              bundle.Tenant.ID,
			OrgUnitID:             bundle.Branch.ID,
			TicketNo:              rbTicketNo,
			Title:                 "Rolled Back Ticket",
			Description:           "Must never commit",
			Status:                "open",
			Priority:              2,
			EstimatedCostMinor:    1000,
			CurrencyCode:          "IDR",
			RequesterMembershipID: bundle.Membership.ID,
		}); err != nil {
			return err
		}
		if _, err := outbox.PublishTx(ctx, tx, outbox.Event{
			TenantID:       bundle.Tenant.ID,
			Topic:          helpdesk.TopicTicketCreated,
			IdempotencyKey: rbIdemKey,
			Payload:        []byte(`{"ticket_no":"` + rbTicketNo + `"}`),
			TraceID:        rbTrace,
		}); err != nil {
			return err
		}
		jobRes, err := h.jobSvc.EnqueueTx(ctx, tx, helpdesk.TicketCreatedNotifyArgs{
			TenantID: bundle.Tenant.ID.String(),
			TicketID: rbTicketID.String(),
			TicketNo: rbTicketNo,
			Title:    "Rolled Back Ticket",
			TraceID:  rbTrace,
		}, &river.InsertOpts{Queue: helpdesk.QueueHelpdesk})
		if err != nil {
			return err
		}
		rbJobID = jobRes.Job.ID
		return sentinelErr
	})
	if !errors.Is(err, sentinelErr) {
		t.Fatalf("expected sentinelErr, got %v", err)
	}

	if err := h.env.TxManager.WithinTx(ctx, bundle.TxContext, func(tx pgx.Tx) error {
		var cnt int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM app_helpdesk.tickets WHERE id = $1`, rbTicketID).Scan(&cnt); err != nil {
			return err
		}
		if cnt != 0 {
			return fmt.Errorf("expected 0 committed tickets after rollback, got %d", cnt)
		}
		return nil
	}); err != nil {
		t.Fatalf("verify rolled back ticket: %v", err)
	}

	if err := h.env.TxManager.WithinSystemTx(ctx, testkit.NewTraceID("hd-rb-chk"), uuid.Nil, func(tx pgx.Tx) error {
		var outboxCnt int
		if err := tx.QueryRow(ctx,
			`SELECT count(*) FROM core.outbox_events WHERE tenant_id = $1 AND idempotency_key = $2`,
			bundle.Tenant.ID, rbIdemKey,
		).Scan(&outboxCnt); err != nil {
			return err
		}
		if outboxCnt != 0 {
			return fmt.Errorf("expected 0 outbox rows after rollback, got %d", outboxCnt)
		}
		var jobCnt int
		if err := tx.QueryRow(ctx,
			`SELECT count(*) FROM core.river_job WHERE id = $1 OR args->>'ticket_id' = $2`,
			rbJobID, rbTicketID.String(),
		).Scan(&jobCnt); err != nil {
			return err
		}
		if jobCnt != 0 {
			return fmt.Errorf("expected 0 river jobs after rollback, got %d", jobCnt)
		}
		return nil
	}); err != nil {
		t.Fatalf("verify rolled back outbox/river: %v", err)
	}

	// 2. Commit path: CreateTicket -> outbox published AND ephemeral SMTP receives email.
	uniqueTitle := "SMTP Atomic Ticket " + strings.ReplaceAll(testkit.MustUUIDv7(t).String()[24:], "-", "")
	commitTrace := testkit.NewTraceID("hd-smtp-ok")
	crResp, err := h.ticketClient.CreateTicket(authedCtx(ctx, tok, commitTrace), &helpdeskv1.CreateTicketRequest{
		Title:         uniqueTitle,
		Description:   "Verify atomic outbox + River SMTP delivery",
		Status:        helpdeskv1.TicketStatus_TICKET_STATUS_OPEN,
		Priority:      1,
		EstimatedCost: "250000.00",
		CurrencyCode:  "IDR",
	})
	if err != nil {
		t.Fatalf("CreateTicket: %v", err)
	}
	ticketNo := crResp.GetTicket().GetTicketNo()
	expectedPrefix := fmt.Sprintf("TKT-%d-", time.Now().UTC().Year())
	if !strings.HasPrefix(ticketNo, expectedPrefix) {
		t.Fatalf("ticket_no = %q, want prefix %q", ticketNo, expectedPrefix)
	}

	// Poll core.outbox_events until status = 'published'.
	waitCondition(t, 10*time.Second, "outbox event published", func() (bool, error) {
		var status string
		err := h.env.TxManager.WithinSystemTx(ctx, testkit.NewTraceID("hd-ob-chk"), uuid.Nil, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx,
				`SELECT status FROM core.outbox_events WHERE tenant_id = $1 AND trace_id = $2 AND topic = $3 LIMIT 1`,
				bundle.Tenant.ID, pgtype.Text{String: commitTrace, Valid: true}, helpdesk.TopicTicketCreated,
			).Scan(&status)
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		return status == "published", nil
	})

	// Wait for ephemeral SMTP server to receive the email containing ticketNo and uniqueTitle.
	if err := smtpSrv.waitForMessage(10*time.Second, func(body string) bool {
		return strings.Contains(body, ticketNo) && strings.Contains(body, uniqueTitle)
	}); err != nil {
		t.Fatalf("ephemeral SMTP delivery check: %v", err)
	}
}

func TestHelpdeskOptimisticLockingAndRefRegistry(t *testing.T) {
	ctx := context.Background()
	h := newHelpdeskHarness(t, "", false)

	bundle := testkit.SeedTenantBundle(t, ctx, h.env, "hd-lock", "supervisor")
	tok := loginTestUser(t, ctx, h.authClient, bundle.User.Email, bundle.Password, bundle.Tenant.Slug)

	// 1. Optimistic locking: stale version returns VERSION_CONFLICT.
	cr, err := h.ticketClient.CreateTicket(authedCtx(ctx, tok, ""), &helpdeskv1.CreateTicketRequest{
		Title:         "Optimistic Lock Ticket",
		Status:        helpdeskv1.TicketStatus_TICKET_STATUS_OPEN,
		Priority:      2,
		EstimatedCost: "50000.00",
		CurrencyCode:  "IDR",
	})
	if err != nil {
		t.Fatalf("CreateTicket: %v", err)
	}
	tk := cr.GetTicket()

	upd, err := h.ticketClient.UpdateTicket(authedCtx(ctx, tok, ""), &helpdeskv1.UpdateTicketRequest{
		Id:            tk.GetId(),
		Version:       tk.GetVersion(),
		Title:         "Optimistic Lock Ticket v2",
		Status:        helpdeskv1.TicketStatus_TICKET_STATUS_IN_PROGRESS,
		Priority:      2,
		EstimatedCost: "50000.00",
		CurrencyCode:  "IDR",
	})
	if err != nil {
		t.Fatalf("UpdateTicket v1->v2: %v", err)
	}
	if upd.GetTicket().GetVersion() <= tk.GetVersion() {
		t.Fatalf("expected version bump, got %d -> %d", tk.GetVersion(), upd.GetTicket().GetVersion())
	}

	_, staleErr := h.ticketClient.UpdateTicket(authedCtx(ctx, tok, ""), &helpdeskv1.UpdateTicketRequest{
		Id:            tk.GetId(),
		Version:       upd.GetTicket().GetVersion() - 1,
		Title:         "Stale Update",
		Status:        helpdeskv1.TicketStatus_TICKET_STATUS_CLOSED,
		Priority:      3,
		EstimatedCost: "50000.00",
		CurrencyCode:  "IDR",
	})
	assertConnectDetailCode(t, staleErr, connect.CodeFailedPrecondition, "VERSION_CONFLICT")

	// 2. Reference registry delete guard: REFERENCE_IN_USE -> unregister -> DeleteTicket succeeds.
	ticketUUID := uuid.MustParse(tk.GetId())
	sourceID := testkit.MustUUIDv7(t)
	if err := h.env.TxManager.WithinTx(ctx, bundle.TxContext, func(tx pgx.Tx) error {
		_, err := h.refSvc.RegisterTx(ctx, tx, refregistry.Reference{
			TenantID:     bundle.Tenant.ID,
			SourceModule: "billing",
			SourceEntity: "billing.invoice",
			SourceID:     sourceID,
			TargetEntity: "helpdesk.ticket",
			TargetID:     ticketUUID,
		})
		return err
	}); err != nil {
		t.Fatalf("RegisterTx: %v", err)
	}

	_, refErr := h.ticketClient.DeleteTicket(authedCtx(ctx, tok, ""), &helpdeskv1.DeleteTicketRequest{Id: tk.GetId()})
	assertConnectDetailCode(t, refErr, connect.CodeFailedPrecondition, "REFERENCE_IN_USE")

	if err := h.env.TxManager.WithinTx(ctx, bundle.TxContext, func(tx pgx.Tx) error {
		_, err := h.refSvc.UnregisterTx(ctx, tx, "billing.invoice", sourceID, "helpdesk.ticket", ticketUUID)
		return err
	}); err != nil {
		t.Fatalf("UnregisterTx: %v", err)
	}

	delResp, err := h.ticketClient.DeleteTicket(authedCtx(ctx, tok, ""), &helpdeskv1.DeleteTicketRequest{Id: tk.GetId()})
	if err != nil || !delResp.GetDeleted() {
		t.Fatalf("DeleteTicket after unregister: resp=%+v err=%v", delResp, err)
	}

	// 3. UploadAttachment verifies core.files + ticket_attachments + ticket.attachment_file_id + SHA-256.
	attTicket, err := h.ticketClient.CreateTicket(authedCtx(ctx, tok, ""), &helpdeskv1.CreateTicketRequest{
		Title:         "Attachment Verification Ticket",
		Status:        helpdeskv1.TicketStatus_TICKET_STATUS_OPEN,
		Priority:      2,
		EstimatedCost: "0.00",
		CurrencyCode:  "IDR",
	})
	if err != nil {
		t.Fatalf("CreateTicket for attachment: %v", err)
	}
	attPayload := []byte("helpdesk-attachment-sha256-proof-payload")
	sum := sha256.Sum256(attPayload)
	wantSHA := hex.EncodeToString(sum[:])

	upResp, err := h.ticketClient.UploadAttachment(authedCtx(ctx, tok, ""), &helpdeskv1.UploadAttachmentRequest{
		TicketId: attTicket.GetTicket().GetId(),
		Filename: "diag.log",
		MimeType: "text/plain",
		Content:  attPayload,
	})
	if err != nil {
		t.Fatalf("UploadAttachment: %v", err)
	}
	if upResp.GetAttachment().GetSha256() != wantSHA {
		t.Fatalf("attachment sha256 = %q, want %q", upResp.GetAttachment().GetSha256(), wantSHA)
	}
	if upResp.GetTicket().GetAttachmentFileId() != upResp.GetAttachment().GetFileId() {
		t.Fatalf("ticket attachment_file_id = %q, want %q", upResp.GetTicket().GetAttachmentFileId(), upResp.GetAttachment().GetFileId())
	}

	fileUUID := uuid.MustParse(upResp.GetAttachment().GetFileId())
	attTicketUUID := uuid.MustParse(attTicket.GetTicket().GetId())
	if err := h.env.TxManager.WithinTx(ctx, bundle.TxContext, func(tx pgx.Tx) error {
		coreFile, err := db.New(tx).GetFileByID(ctx, fileUUID)
		if err != nil {
			return fmt.Errorf("GetFileByID: %w", err)
		}
		if coreFile.Sha256 != wantSHA || coreFile.SizeBytes != int64(len(attPayload)) {
			return fmt.Errorf("core.files mismatch: sha=%q size=%d", coreFile.Sha256, coreFile.SizeBytes)
		}
		atts, err := helpdeskdb.New(tx).ListTicketAttachmentsByTicket(ctx, attTicketUUID)
		if err != nil {
			return fmt.Errorf("ListTicketAttachmentsByTicket: %w", err)
		}
		if len(atts) != 1 || atts[0].FileID != fileUUID || atts[0].Sha256 != wantSHA {
			return fmt.Errorf("ticket_attachments mismatch: %+v", atts)
		}
		return nil
	}); err != nil {
		t.Fatalf("verify attachment DB records: %v", err)
	}

	// 4. ListTickets QueryDSL filtering, sorting (priority DESC), and cursor pagination (PageSize: 2, 0 duplicates).
	specs := []struct {
		title    string
		status   helpdeskv1.TicketStatus
		priority int32
	}{
		{"QueryDSL Ticket 1", helpdeskv1.TicketStatus_TICKET_STATUS_OPEN, 4},
		{"QueryDSL Ticket 2", helpdeskv1.TicketStatus_TICKET_STATUS_IN_PROGRESS, 1},
		{"QueryDSL Ticket 3", helpdeskv1.TicketStatus_TICKET_STATUS_OPEN, 2},
		{"QueryDSL Ticket 4", helpdeskv1.TicketStatus_TICKET_STATUS_RESOLVED, 3},
	}
	for _, sp := range specs {
		if _, err := h.ticketClient.CreateTicket(authedCtx(ctx, tok, ""), &helpdeskv1.CreateTicketRequest{
			Title:         sp.title,
			Status:        sp.status,
			Priority:      sp.priority,
			EstimatedCost: "10.00",
			CurrencyCode:  "IDR",
		}); err != nil {
			t.Fatalf("CreateTicket(%s): %v", sp.title, err)
		}
	}

	filteredResp, err := h.ticketClient.ListTickets(authedCtx(ctx, tok, ""), &helpdeskv1.ListTicketsRequest{
		Query: &queryv1.QueryRequest{
			Filters: []*queryv1.FilterClause{
				{
					Field:    "status",
					Operator: queryv1.FilterOperator_FILTER_OPERATOR_EQ,
					Value:    "open",
				},
			},
			PageSize: 20,
		},
	})
	if err != nil {
		t.Fatalf("ListTickets filtered: %v", err)
	}
	if len(filteredResp.GetTickets()) != 3 {
		t.Fatalf("expected 3 open tickets, got %d", len(filteredResp.GetTickets()))
	}
	for _, tk := range filteredResp.GetTickets() {
		if tk.GetStatus() != helpdeskv1.TicketStatus_TICKET_STATUS_OPEN {
			t.Fatalf("expected TICKET_STATUS_OPEN, got %v", tk.GetStatus())
		}
	}

	// Walk all 5 active tickets with priority DESC sort and PageSize=2 cursor pagination.
	seenIDs := make(map[string]struct{})
	lastPriority := int32(5)
	cursor := ""
	pages := 0
	for {
		pages++
		pageResp, err := h.ticketClient.ListTickets(authedCtx(ctx, tok, ""), &helpdeskv1.ListTicketsRequest{
			Query: &queryv1.QueryRequest{
				Sorts: []*queryv1.SortClause{
					{Field: "priority", Direction: queryv1.SortDirection_SORT_DIRECTION_DESC},
				},
				Cursor:   cursor,
				PageSize: 2,
			},
		})
		if err != nil {
			t.Fatalf("ListTickets page %d: %v", pages, err)
		}
		for _, tk := range pageResp.GetTickets() {
			if _, dup := seenIDs[tk.GetId()]; dup {
				t.Fatalf("duplicate ticket %s across cursor pages", tk.GetId())
			}
			seenIDs[tk.GetId()] = struct{}{}
			if tk.GetPriority() > lastPriority {
				t.Fatalf("priority not sorted DESC: got %d after %d", tk.GetPriority(), lastPriority)
			}
			lastPriority = tk.GetPriority()
		}
		pi := pageResp.GetPageInfo()
		if pi == nil || !pi.GetHasNextPage() {
			break
		}
		if pi.GetNextCursor() == "" {
			t.Fatal("HasNextPage=true but NextCursor is empty")
		}
		cursor = pi.GetNextCursor()
		if pages > 10 {
			t.Fatal("cursor pagination exceeded expected page count")
		}
	}
	if len(seenIDs) != 5 {
		t.Fatalf("expected 5 total unique tickets across pages, got %d", len(seenIDs))
	}
	if pages < 3 {
		t.Fatalf("expected at least 3 pages for 5 items with PageSize=2, got %d", pages)
	}
}

func TestHelpdeskDecimalValidation(t *testing.T) {
	ctx := context.Background()
	h := newHelpdeskHarness(t, "", false)

	bundle := testkit.SeedTenantBundle(t, ctx, h.env, "hd-val", "agent")
	tok := loginTestUser(t, ctx, h.authClient, bundle.User.Email, bundle.Password, bundle.Tenant.Slug)

	for _, badCost := range []string{"-1.00", "abc", "10.999"} {
		_, err := h.ticketClient.CreateTicket(authedCtx(ctx, tok, ""), &helpdeskv1.CreateTicketRequest{
			Title:         "Valid Ticket Title",
			Status:        helpdeskv1.TicketStatus_TICKET_STATUS_OPEN,
			Priority:      2,
			EstimatedCost: badCost,
			CurrencyCode:  "IDR",
		})
		detail := assertConnectDetailCode(t, err, connect.CodeInvalidArgument, "VALIDATION_FAILED")
		if !hasFieldError(detail, "estimated_cost") {
			t.Fatalf("estimated_cost=%q: expected FieldErrorInfo for estimated_cost, got %+v", badCost, detail.GetFieldErrors())
		}
	}

	_, titleErr := h.ticketClient.CreateTicket(authedCtx(ctx, tok, ""), &helpdeskv1.CreateTicketRequest{
		Title:         "ab",
		Status:        helpdeskv1.TicketStatus_TICKET_STATUS_OPEN,
		Priority:      2,
		EstimatedCost: "100.00",
		CurrencyCode:  "IDR",
	})
	titleDetail := assertConnectDetailCode(t, titleErr, connect.CodeInvalidArgument, "VALIDATION_FAILED")
	if !hasFieldError(titleDetail, "title") {
		t.Fatalf("expected FieldErrorInfo for title, got %+v", titleDetail.GetFieldErrors())
	}
}

func TestYggNewCLISmoke(t *testing.T) {
	repoRoot, err := filepath.Abs("../..")
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}

	binDir := t.TempDir()
	binName := "ygg"
	if runtime.GOOS == "windows" {
		binName = "ygg.exe"
	}
	yggBin := filepath.Join(binDir, binName)

	buildCLI := exec.Command("go", "build", "-o", yggBin, "./cmd/ygg")
	buildCLI.Dir = repoRoot
	if out, err := buildCLI.CombinedOutput(); err != nil {
		t.Fatalf("build cmd/ygg: %v\n%s", err, out)
	}

	workDir := t.TempDir()
	scaffoldCmd := exec.Command(yggBin, "new", "demo", "--dir", workDir)
	if out, err := scaffoldCmd.CombinedOutput(); err != nil {
		t.Fatalf("ygg new demo: %v\n%s", err, out)
	}

	demoDir := filepath.Join(workDir, "demo")
	for _, rel := range []string{
		"go.mod",
		"embed.go",
		"cmd/server/main.go",
		"ui/package.json",
		"docker-compose.yml",
		"ui/build/index.html",
	} {
		if _, err := os.Stat(filepath.Join(demoDir, filepath.FromSlash(rel))); err != nil {
			t.Fatalf("missing scaffolded file %s: %v", rel, err)
		}
	}

	goModPath := filepath.Join(demoDir, "go.mod")
	goModBytes, err := os.ReadFile(goModPath)
	if err != nil {
		t.Fatalf("read demo/go.mod: %v", err)
	}
	replaceLine := fmt.Sprintf("\nreplace github.com/Setiawan-22/yggdrasil => %s\n", strconv.Quote(filepath.ToSlash(repoRoot)))
	if err := os.WriteFile(goModPath, append(goModBytes, []byte(replaceLine)...), 0o644); err != nil {
		t.Fatalf("update demo/go.mod: %v", err)
	}

	goSumBytes, err := os.ReadFile(filepath.Join(repoRoot, "go.sum"))
	if err == nil {
		if writeErr := os.WriteFile(filepath.Join(demoDir, "go.sum"), goSumBytes, 0o644); writeErr != nil {
			t.Fatalf("copy go.sum: %v", writeErr)
		}
	}

	tidyCmd := exec.Command("go", "mod", "tidy")
	tidyCmd.Dir = demoDir
	if out, err := tidyCmd.CombinedOutput(); err != nil {
		t.Fatalf("demo go mod tidy: %v\n%s", err, out)
	}

	buildDemo := exec.Command("go", "build", "./...")
	buildDemo.Dir = demoDir
	if out, err := buildDemo.CombinedOutput(); err != nil {
		t.Fatalf("demo go build ./...: %v\n%s", err, out)
	}
}

func hasFieldError(detail *errv1.ErrorDetail, field string) bool {
	for _, fe := range detail.GetFieldErrors() {
		if fe.GetField() == field {
			return true
		}
	}
	return false
}

func waitCondition(t *testing.T, timeout time.Duration, desc string, fn func() (bool, error)) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var lastErr error
	for time.Now().Before(deadline) {
		ok, err := fn()
		if err == nil && ok {
			return
		}
		lastErr = err
		time.Sleep(40 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s (lastErr=%v)", desc, lastErr)
}

type ephemeralSMTPServer struct {
	addr     string
	ln       net.Listener
	mu       sync.Mutex
	messages []string
	notify   chan struct{}
}

func startEphemeralSMTPServer(t *testing.T) *ephemeralSMTPServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen ephemeral SMTP: %v", err)
	}
	srv := &ephemeralSMTPServer{
		addr:   ln.Addr().String(),
		ln:     ln,
		notify: make(chan struct{}, 1),
	}
	t.Cleanup(func() {
		_ = ln.Close()
	})

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go srv.handleConn(conn)
		}
	}()

	return srv
}

func (s *ephemeralSMTPServer) handleConn(conn net.Conn) {
	defer func() {
		_ = conn.Close()
	}()
	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))

	writeLine := func(line string) error {
		_, err := conn.Write([]byte(line + "\r\n"))
		return err
	}

	if err := writeLine("220 localhost ESMTP test"); err != nil {
		return
	}

	reader := bufio.NewReader(conn)
	inData := false
	var dataBuf bytes.Buffer

	for {
		rawLine, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		line := strings.TrimRight(rawLine, "\r\n")

		if inData {
			if line == "." {
				inData = false
				s.mu.Lock()
				s.messages = append(s.messages, dataBuf.String())
				s.mu.Unlock()
				select {
				case s.notify <- struct{}{}:
				default:
				}
				dataBuf.Reset()
				if err := writeLine("250 OK"); err != nil {
					return
				}
				continue
			}
			if strings.HasPrefix(line, "..") {
				line = line[1:]
			}
			dataBuf.WriteString(line)
			dataBuf.WriteByte('\n')
			continue
		}

		upper := strings.ToUpper(line)
		switch {
		case strings.HasPrefix(upper, "EHLO"), strings.HasPrefix(upper, "HELO"):
			if err := writeLine("250 localhost"); err != nil {
				return
			}
		case strings.HasPrefix(upper, "MAIL FROM:"), strings.HasPrefix(upper, "RCPT TO:"), upper == "NOOP", upper == "RSET":
			if err := writeLine("250 OK"); err != nil {
				return
			}
		case upper == "DATA":
			inData = true
			dataBuf.Reset()
			if err := writeLine("354 Start mail input; end with <CRLF>.<CRLF>"); err != nil {
				return
			}
		case upper == "QUIT":
			_ = writeLine("221 Bye")
			return
		default:
			if err := writeLine("250 OK"); err != nil {
				return
			}
		}
	}
}

func (s *ephemeralSMTPServer) waitForMessage(timeout time.Duration, match func(string) bool) error {
	deadline := time.After(timeout)
	for {
		s.mu.Lock()
		for _, msg := range s.messages {
			if match(msg) {
				s.mu.Unlock()
				return nil
			}
		}
		s.mu.Unlock()

		select {
		case <-s.notify:
		case <-deadline:
			s.mu.Lock()
			count := len(s.messages)
			s.mu.Unlock()
			return fmt.Errorf("timed out after %s waiting for matching SMTP message (received=%d)", timeout, count)
		}
	}
}
