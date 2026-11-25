package notify_test

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	connect "connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	notifyv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/notify/v1"
	"github.com/Setiawan-22/yggdrasil/gen/go/ygg/notify/v1/notifyv1connect"
	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/jobs"
	"github.com/Setiawan-22/yggdrasil/kernel/notify"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/realtime"
	"github.com/Setiawan-22/yggdrasil/kernel/resiliency"
	"github.com/Setiawan-22/yggdrasil/kernel/testkit"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
)

type capturedEmail struct {
	From string
	To   []string
	Data string
}

type fakeSMTPServer struct {
	addr     string
	listener net.Listener
	mu       sync.Mutex
	messages []capturedEmail
	wg       sync.WaitGroup
}

func startFakeSMTP(t *testing.T) *fakeSMTPServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen fake smtp: %v", err)
	}
	s := &fakeSMTPServer{addr: ln.Addr().String(), listener: ln}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			s.wg.Add(1)
			go func(conn net.Conn) {
				defer s.wg.Done()
				defer conn.Close()
				s.handleConn(conn)
			}(c)
		}
	}()
	t.Cleanup(func() {
		_ = s.listener.Close()
		s.wg.Wait()
	})
	return s
}

func (s *fakeSMTPServer) handleConn(conn net.Conn) {
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	tp := textproto.NewConn(conn)
	defer tp.Close()

	_ = tp.PrintfLine("220 fake.smtp.local ESMTP ready")
	var msg capturedEmail
	for {
		line, err := tp.ReadLine()
		if err != nil {
			return
		}
		upper := strings.ToUpper(line)
		switch {
		case strings.HasPrefix(upper, "EHLO"), strings.HasPrefix(upper, "HELO"):
			_ = tp.PrintfLine("250-fake.smtp.local")
			_ = tp.PrintfLine("250 OK")
		case strings.HasPrefix(upper, "MAIL FROM:"):
			msg.From = strings.TrimSpace(line[len("MAIL FROM:"):])
			_ = tp.PrintfLine("250 OK")
		case strings.HasPrefix(upper, "RCPT TO:"):
			msg.To = append(msg.To, strings.TrimSpace(line[len("RCPT TO:"):]))
			_ = tp.PrintfLine("250 OK")
		case strings.HasPrefix(upper, "DATA"):
			_ = tp.PrintfLine("354 End data with <CR><LF>.<CR><LF>")
			lines, dErr := tp.ReadDotLines()
			if dErr != nil {
				return
			}
			msg.Data = strings.Join(lines, "\n")
			s.mu.Lock()
			s.messages = append(s.messages, msg)
			s.mu.Unlock()
			_ = tp.PrintfLine("250 2.0.0 queued")
		case strings.HasPrefix(upper, "QUIT"):
			_ = tp.PrintfLine("221 Bye")
			return
		default:
			_ = tp.PrintfLine("250 OK")
		}
	}
}

func (s *fakeSMTPServer) Messages() []capturedEmail {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]capturedEmail, len(s.messages))
	copy(out, s.messages)
	return out
}

func TestEmailAndWebhookNotifiers_WithCircuitBreakerAndSignatures(t *testing.T) {
	ctx := context.Background()
	logger := obs.NewLogger(io.Discard, slog.LevelInfo)

	// 1. Email delivery to fake local SMTP + CRLF subject injection sanitization.
	smtpSrv := startFakeSMTP(t)
	host, portStr, _ := net.SplitHostPort(smtpSrv.addr)
	port, _ := strconv.Atoi(portStr)

	emailDriver, err := notify.NewEmailNotifier(notify.EmailConfig{
		Host:   host,
		Port:   port,
		From:   "noreply@yggdrasil.test",
		Logger: logger,
	})
	if err != nil {
		t.Fatalf("NewEmailNotifier: %v", err)
	}

	if err := emailDriver.Send(ctx, notify.Message{
		NotificationID:   uuid.New(),
		TenantID:         uuid.New(),
		Channel:          notify.ChannelEmail,
		RecipientAddress: "agent@example.com",
		Title:            "Ticket Approved\r\nBcc: evil@attacker.com",
		Body:             "Your ticket #42 was approved.",
		TraceID:          "tr-email-1",
	}); err != nil {
		t.Fatalf("EmailNotifier.Send: %v", err)
	}

	msgs := smtpSrv.Messages()
	if len(msgs) != 1 {
		t.Fatalf("captured SMTP messages = %d, want 1", len(msgs))
	}
	if strings.Contains(msgs[0].Data, "\nBcc:") {
		t.Fatalf("header injection not stripped: %s", msgs[0].Data)
	}
	if !strings.Contains(msgs[0].Data, "Your ticket #42 was approved.") {
		t.Fatalf("missing body in SMTP message: %s", msgs[0].Data)
	}

	// Reject header breaks in recipient address.
	badEmailErr := emailDriver.Send(ctx, notify.Message{
		RecipientAddress: "victim@example.com\r\nBcc: evil@attacker.com",
		Title:            "Hello",
		Body:             "World",
	})
	if badEmailErr == nil {
		t.Fatal("expected ValidationFailed on header break in RecipientAddress")
	}

	// 2. Webhook delivery with HMAC-SHA256 + CircuitBreaker trip on failures.
	secret := []byte("webhook-signing-secret-xyz")
	var returnFail atomic.Bool
	var receivedBody []byte
	var receivedSig string

	hookSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if returnFail.Load() {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		receivedBody, _ = io.ReadAll(r.Body)
		receivedSig = r.Header.Get("X-Ygg-Signature-256")
		w.WriteHeader(http.StatusAccepted)
	}))
	t.Cleanup(hookSrv.Close)

	breaker := resiliency.NewCircuitBreaker(resiliency.CircuitBreakerConfig{
		Name:             "test.webhook",
		FailureThreshold: 2,
		ResetTimeout:     time.Minute,
		Logger:           logger,
	})
	whDriver := notify.NewWebhookNotifier(notify.WebhookConfig{
		SigningSecret: secret,
		Breaker:       breaker,
		Logger:        logger,
	})

	if err := whDriver.Send(ctx, notify.Message{
		NotificationID:   uuid.New(),
		TenantID:         uuid.New(),
		Channel:          notify.ChannelWebhook,
		RecipientAddress: hookSrv.URL,
		Title:            "Approval Needed",
		Body:             "Please review ticket T-9",
		Payload:          json.RawMessage(`{"ticket_id":"T-9"}`),
		TraceID:          "tr-hook-1",
	}); err != nil {
		t.Fatalf("WebhookNotifier.Send: %v", err)
	}

	mac := hmac.New(sha256.New, secret)
	mac.Write(receivedBody)
	expectedSig := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if receivedSig != expectedSig {
		t.Fatalf("webhook signature = %q, want %q", receivedSig, expectedSig)
	}

	// Trip breaker after 2 failures -> 3rd call must short-circuit with SERVICE_UNAVAILABLE.
	returnFail.Store(true)
	_ = whDriver.Send(ctx, notify.Message{RecipientAddress: hookSrv.URL, Title: "f1"})
	_ = whDriver.Send(ctx, notify.Message{RecipientAddress: hookSrv.URL, Title: "f2"})
	openErr := whDriver.Send(ctx, notify.Message{RecipientAddress: hookSrv.URL, Title: "f3"})
	var ce *errcontract.Error
	if !errors.As(openErr, &ce) || ce.Code != "SERVICE_UNAVAILABLE" {
		t.Fatalf("expected SERVICE_UNAVAILABLE from open CircuitBreaker, got %v", openErr)
	}
}

func TestGateway_InAppSSETemplatesRPCAndRiverAtomicity(t *testing.T) {
	ctx := context.Background()
	env := testkit.NewEnv(t)
	logger := obs.NewLogger(io.Discard, slog.LevelInfo)
	jwtSecret := []byte("yggdrasil-notify-gateway-test-secret-0123")

	queueName := "notify_" + strings.ReplaceAll(testkit.MustUUIDv7(t).String()[:8], "-", "")
	smtpSrv := startFakeSMTP(t)
	host, portStr, _ := net.SplitHostPort(smtpSrv.addr)
	port, _ := strconv.Atoi(portStr)
	emailDriver, err := notify.NewEmailNotifier(notify.EmailConfig{Host: host, Port: port, From: "noreply@ygg.test", Logger: logger})
	if err != nil {
		t.Fatalf("NewEmailNotifier: %v", err)
	}

	jobSvc, err := jobs.New(jobs.Config{
		Pool:   env.Pool,
		Schema: "core",
		Queues: map[string]river.QueueConfig{
			queueName: {MaxWorkers: 2},
		},
		FetchPollInterval: 40 * time.Millisecond,
		Logger:            logger,
	})
	if err != nil {
		t.Fatalf("jobs.New: %v", err)
	}

	hub := realtime.New(realtime.HubConfig{
		AuthConfig: &iam.AuthConfig{JWTSecret: jwtSecret, Logger: logger},
		Logger:     logger,
	})
	if err := hub.Start(ctx); err != nil {
		t.Fatalf("hub.Start: %v", err)
	}
	t.Cleanup(func() { _ = hub.Stop(context.Background()) })

	svc, err := notify.New(notify.ServiceConfig{
		TxManager: env.TxManager,
		Jobs:      jobSvc,
		Hub:       hub,
		Email:     emailDriver,
		QueueName: queueName,
		Logger:    logger,
	})
	if err != nil {
		t.Fatalf("notify.New: %v", err)
	}

	if err := jobSvc.Start(ctx); err != nil {
		t.Fatalf("jobSvc.Start: %v", err)
	}
	t.Cleanup(func() { _ = jobSvc.Stop(context.Background()) })

	rpcHandler, err := notify.NewRPCHandler(notify.RPCHandlerConfig{Service: svc, Logger: logger})
	if err != nil {
		t.Fatalf("NewRPCHandler: %v", err)
	}

	mux := http.NewServeMux()
	_ = hub.RegisterRoutes(mux, nil)
	rpcSrv := connect.NewServer(
		errcontract.NewInterceptor(logger),
		iam.AuthInterceptor(iam.AuthConfig{TxManager: env.TxManager, JWTSecret: jwtSecret, Logger: logger}),
	)
	_ = rpcHandler.RegisterRoutes(mux, rpcSrv)
	connecthttp.Mount(mux, rpcSrv)

	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	bAdmin := testkit.SeedTenantBundle(t, ctx, env, "ntfadmin", "admin")
	u2 := testkit.CreateUser(t, ctx, env)
	m2 := testkit.CreateMembership(t, ctx, env, bAdmin.TxContext, u2.ID, uuid.NullUUID{UUID: bAdmin.Branch.ID, Valid: true}, "agent")
	p2 := iam.Principal{
		UserID:        u2.ID,
		TenantID:      bAdmin.Tenant.ID,
		OrgUnitID:     bAdmin.Branch.ID,
		MembershipID:  m2.ID,
		PrincipalType: txmanager.PrincipalUser,
		Roles:         []string{"agent"},
		Authenticated: true,
		AuthMethod:    iam.AuthMethodJWT,
	}

	adminTok := testkit.SignTestJWT(t, bAdmin.Principal, jwtSecret)
	u2Tok := testkit.SignTestJWT(t, p2, jwtSecret)

	client := notifyv1connect.NewNotificationServiceClient(connect.NewClient(
		connecthttp.NewTransport(ts.Client(), ts.URL),
	))
	authCall := func(tok string) context.Context {
		c, info := connect.NewClientContext(ctx)
		info.RequestHeader().Set("Authorization", "Bearer "+tok)
		return c
	}

	// 1. Open SSE connection for u2 to capture live In-App delivery.
	sseReq, _ := http.NewRequest(http.MethodGet, ts.URL+realtime.DefaultSSEPath, nil)
	sseReq.Header.Set("Authorization", "Bearer "+u2Tok)
	sseResp, err := (&http.Client{}).Do(sseReq)
	if err != nil {
		t.Fatalf("open SSE: %v", err)
	}
	defer sseResp.Body.Close()
	sseReader := bufio.NewReader(sseResp.Body)
	for {
		line, _ := sseReader.ReadString('\n')
		if strings.TrimSpace(line) == "" {
			break
		}
	}

	// 2. Non-admin cannot upsert notification template; admin can upsert tenant override.
	tplKey := "ticket.approved." + strings.ReplaceAll(testkit.MustUUIDv7(t).String()[:8], "-", "")
	_, permErr := client.UpsertTemplate(authCall(u2Tok), &notifyv1.UpsertTemplateRequest{
		TemplateKey: tplKey,
		Channel:     "in_app",
		Locale:      "id-ID",
		SubjectTpl:  "Tiket {{.Code}} Disetujui",
		BodyTpl:     "Disetujui oleh {{.Actor}}",
		IsActive:    true,
	})
	var cErr *connect.Error
	if !errors.As(permErr, &cErr) || cErr.Code() != connect.CodePermissionDenied {
		t.Fatalf("non-admin UpsertTemplate want PermissionDenied, got %v", permErr)
	}

	if _, err := client.UpsertTemplate(authCall(adminTok), &notifyv1.UpsertTemplateRequest{
		TemplateKey: tplKey,
		Channel:     "in_app",
		Locale:      "id-ID",
		SubjectTpl:  "Tiket {{.Code}} Disetujui",
		BodyTpl:     "Disetujui oleh {{.Actor}}",
		IsActive:    true,
	}); err != nil {
		t.Fatalf("admin UpsertTemplate: %v", err)
	}

	// 3. Send synchronous In-App notification rendered from template -> persisted + pushed via SSE.
	sentInApp, err := svc.Send(ctx, bAdmin.TxContext, notify.SendRequest{
		Channel:               notify.ChannelInApp,
		RecipientMembershipID: uuid.NullUUID{UUID: m2.ID, Valid: true},
		OrgUnitID:             uuid.NullUUID{UUID: bAdmin.Branch.ID, Valid: true},
		UserID:                uuid.NullUUID{UUID: u2.ID, Valid: true},
		TemplateKey:           tplKey,
		Locale:                "id-ID",
		Vars:                  map[string]any{"Code": "INC-101", "Actor": "Supervisor"},
		Payload:               json.RawMessage(`{"ticket_code":"INC-101"}`),
	})
	if err != nil {
		t.Fatalf("svc.Send(in_app): %v", err)
	}
	if sentInApp.Title != "Tiket INC-101 Disetujui" || sentInApp.Status != "sent" {
		t.Fatalf("unexpected InApp notification: %+v", sentInApp)
	}

	// Verify SSE delivered notification.created to u2.
	sseCh := make(chan string, 1)
	go func() {
		var lines []string
		for {
			line, lErr := sseReader.ReadString('\n')
			if lErr != nil {
				return
			}
			tLine := strings.TrimRight(line, "\r\n")
			if tLine == "" {
				sseCh <- strings.Join(lines, "\n")
				return
			}
			lines = append(lines, tLine)
		}
	}()
	select {
	case rawFrame := <-sseCh:
		if !strings.Contains(rawFrame, "event: notification.created") || !strings.Contains(rawFrame, "INC-101") {
			t.Fatalf("unexpected SSE notification frame: %s", rawFrame)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for In-App SSE frame")
	}

	// 4. ListNotifications & MarkAsRead strictly isolated per membership.
	listU2, err := client.ListNotifications(authCall(u2Tok), &notifyv1.ListNotificationsRequest{})
	if err != nil {
		t.Fatalf("u2 ListNotifications: %v", err)
	}
	if len(listU2.GetItems()) != 1 || listU2.GetUnreadCount() != 1 {
		t.Fatalf("u2 ListNotifications = (%d items, unread=%d), want (1, 1)", len(listU2.GetItems()), listU2.GetUnreadCount())
	}

	// Admin cannot read or MarkAsRead u2's notification.
	_, otherMarkErr := client.MarkAsRead(authCall(adminTok), &notifyv1.MarkAsReadRequest{NotificationId: sentInApp.ID.String()})
	if !errors.As(otherMarkErr, &cErr) || cErr.Code() != connect.CodeNotFound {
		t.Fatalf("other user MarkAsRead want NotFound, got %v", otherMarkErr)
	}

	if _, err := client.MarkAsRead(authCall(u2Tok), &notifyv1.MarkAsReadRequest{NotificationId: sentInApp.ID.String()}); err != nil {
		t.Fatalf("u2 MarkAsRead: %v", err)
	}
	listAfter, err := client.ListNotifications(authCall(u2Tok), &notifyv1.ListNotificationsRequest{UnreadOnly: true})
	if err != nil {
		t.Fatalf("u2 ListNotifications(unread_only): %v", err)
	}
	if len(listAfter.GetItems()) != 0 || listAfter.GetUnreadCount() != 0 {
		t.Fatalf("after MarkAsRead got (%d items, unread=%d), want (0, 0)", len(listAfter.GetItems()), listAfter.GetUnreadCount())
	}

	// 5. EnqueueTx rollback vs commit atomicity for async Email delivery via River + Outbox.
	rollbackSentinel := errors.New("force rollback")
	var abortedID uuid.UUID
	_ = env.TxManager.WithinTx(ctx, bAdmin.TxContext, func(tx pgx.Tx) error {
		n, eErr := svc.EnqueueTx(ctx, tx, bAdmin.TxContext, notify.SendRequest{
			Channel:          notify.ChannelEmail,
			RecipientAddress: "aborted@example.com",
			Title:            "Aborted Email",
			Body:             "Should never be sent",
		})
		if eErr != nil {
			t.Fatalf("EnqueueTx(rollback): %v", eErr)
		}
		abortedID = n.ID
		return rollbackSentinel
	})
	var abortedCount int
	if err := env.TxManager.WithinTx(ctx, bAdmin.TxContext, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT COUNT(*) FROM core.notifications WHERE id = $1`, abortedID).Scan(&abortedCount)
	}); err != nil {
		t.Fatalf("verify rollback count: %v", err)
	}
	if abortedCount != 0 {
		t.Fatalf("rolled-back EnqueueTx left %d notification rows", abortedCount)
	}

	var committedEmail db.CoreNotification
	if err := env.TxManager.WithinTx(ctx, bAdmin.TxContext, func(tx pgx.Tx) error {
		var eErr error
		committedEmail, eErr = svc.EnqueueTx(ctx, tx, bAdmin.TxContext, notify.SendRequest{
			Channel:          notify.ChannelEmail,
			RecipientAddress: "queued@example.com",
			Title:            "Queued River Email",
			Body:             "Delivered by River worker!",
		})
		return eErr
	}); err != nil {
		t.Fatalf("EnqueueTx(commit): %v", err)
	}

	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		var status string
		err := env.TxManager.WithinTx(ctx, bAdmin.TxContext, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT status FROM core.notifications WHERE id = $1`, committedEmail.ID).Scan(&status)
		})
		if err == nil && status == "sent" && len(smtpSrv.Messages()) >= 1 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("River notification worker did not deliver queued email within 8s")
}
