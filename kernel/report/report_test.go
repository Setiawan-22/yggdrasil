package report_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	reportv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/report/v1"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/jobs"
	"github.com/Setiawan-22/yggdrasil/kernel/notify"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/realtime"
	"github.com/Setiawan-22/yggdrasil/kernel/report"
	"github.com/Setiawan-22/yggdrasil/kernel/storage"
	"github.com/Setiawan-22/yggdrasil/kernel/testkit"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"github.com/xuri/excelize/v2"
)

func shortID(id uuid.UUID) string {
	s := strings.ReplaceAll(id.String(), "-", "")
	return s[len(s)-10:]
}

func sampleDefinitionJSON(t *testing.T) []byte {
	t.Helper()
	def := report.ReportDefinition{
		PaperSize:   report.PaperA4,
		Orientation: report.OrientationPortrait,
		Unit:        "mm",
		Margins:     report.MarginsMM{Top: 15, Right: 15, Bottom: 15, Left: 15},
		Ruler:       report.RulerConfig{ShowRuler: true, SnapToGrid: true, GridMM: 5},
		Header: &report.Band{
			HeightMM: 12,
			Blocks: []report.Block{
				{Type: report.BlockText, Content: "Invoice $invoice.code", FontSizePt: 14, FontWeight: "bold"},
			},
		},
		Blocks: []report.Block{
			{Type: report.BlockText, Content: "Customer: ${customer.name}", FontSizePt: 11},
			{Type: report.BlockDivider, StrokeWidthMM: 0.5},
			{
				Type: report.BlockTable,
				Columns: []report.TableColumn{
					{Key: "sku", Label: "SKU", WidthMM: 30},
					{Key: "note", Label: "Note"},
				},
			},
			{Type: report.BlockBarcode, BarcodeFormat: "qr", Content: "https://ygg.local/inv/$invoice.code", WidthMM: 25, HeightMM: 25},
		},
	}
	b, err := json.Marshal(def)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	return b
}

func TestDefinitionValidationAndSanitization(t *testing.T) {
	t.Parallel()

	def, err := report.ParseAndValidateDefinition(sampleDefinitionJSON(t))
	if err != nil {
		t.Fatalf("ParseAndValidateDefinition valid: %v", err)
	}
	if def.WidthMM != 210 || def.HeightMM != 297 {
		t.Fatalf("A4 portrait dimensions = %.1fx%.1f, want 210x297", def.WidthMM, def.HeightMM)
	}

	// Landscape swaps dimensions
	land, err := report.ParseAndValidateDefinition([]byte(`{"paper_size":"Letter","orientation":"landscape","blocks":[]}`))
	if err != nil {
		t.Fatalf("ParseAndValidateDefinition landscape: %v", err)
	}
	if land.WidthMM != 279.4 || land.HeightMM != 215.9 {
		t.Fatalf("Letter landscape dimensions = %.1fx%.1f", land.WidthMM, land.HeightMM)
	}

	// Invalid definitions
	badCases := []string{
		`not-json`,
		`{"paper_size":"A5","blocks":[]}`,
		`{"paper_size":"A4","unit":"px","blocks":[]}`,
		`{"paper_size":"Custom","width_mm":0,"height_mm":100,"blocks":[]}`,
		`{"paper_size":"A4","margins":{"top":-1},"blocks":[]}`,
		`{"paper_size":"A4","blocks":[{"type":"barcode","barcode_format":"pdf417"}]}`,
		`{"paper_size":"A4","blocks":[{"type":"unknown"}]}`,
	}
	for _, raw := range badCases {
		if _, err := report.ParseAndValidateDefinition([]byte(raw)); err == nil {
			t.Fatalf("expected validation error for %s", raw)
		}
	}

	// $variable substitution & Typst escaping
	data := map[string]any{
		"invoice":  map[string]any{"code": `INV-1" #import "evil.typ"`},
		"customer": map[string]any{"name": "PT Nusantara"},
	}
	resolved := report.ResolveVariables("Ref: $invoice.code / ${customer.name} / $missing", data)
	if !strings.Contains(resolved, "PT Nusantara") || strings.Contains(resolved, "$missing") {
		t.Fatalf("unexpected ResolveVariables output: %q", resolved)
	}
	escaped := report.EscapeTypstString(resolved)
	if strings.Contains(escaped, `INV-1" #import`) {
		t.Fatalf("unescaped quote in Typst string: %q", escaped)
	}
	if !strings.Contains(escaped, `INV-1\" #import \"evil.typ\"`) {
		t.Fatalf("expected escaped quotes in Typst string: %q", escaped)
	}
}

func TestDriversCSVXLSXAndTypst(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	def, err := report.ParseAndValidateDefinition(sampleDefinitionJSON(t))
	if err != nil {
		t.Fatalf("ParseAndValidateDefinition: %v", err)
	}

	in := report.RenderInput{
		Definition: def,
		Data: map[string]any{
			"invoice":  map[string]any{"code": "INV-2026-01"},
			"customer": map[string]any{"name": `ACME "Corp"`},
		},
		Rows: []map[string]any{
			{"sku": "SKU-1", "note": "=CMD('calc')"},
			{"sku": "+SUM(1,2)", "note": "Normal"},
		},
		ReportKey: "invoice",
		Title:     "Invoice",
	}

	// CSVDriver
	csvBytes, csvCT, err := (report.CSVDriver{}).Render(ctx, in)
	if err != nil {
		t.Fatalf("CSVDriver.Render: %v", err)
	}
	if !strings.HasPrefix(csvCT, "text/csv") {
		t.Fatalf("unexpected CSV content-type: %s", csvCT)
	}
	csvStr := string(csvBytes)
	if !strings.Contains(csvStr, "'=CMD('calc')") || !strings.Contains(csvStr, "'+SUM(1,2)") {
		t.Fatalf("CSV formula injection not neutralized:\n%s", csvStr)
	}

	// XLSXDriver
	xlsxBytes, xlsxCT, err := (report.XLSXDriver{}).Render(ctx, in)
	if err != nil {
		t.Fatalf("XLSXDriver.Render: %v", err)
	}
	if !strings.Contains(xlsxCT, "spreadsheetml") {
		t.Fatalf("unexpected XLSX content-type: %s", xlsxCT)
	}
	xf, err := excelize.OpenReader(bytes.NewReader(xlsxBytes))
	if err != nil {
		t.Fatalf("excelize.OpenReader: %v", err)
	}
	defer func() { _ = xf.Close() }()
	cellVal, err := xf.GetCellValue("Report", "B2")
	if err != nil {
		t.Fatalf("GetCellValue: %v", err)
	}
	if cellVal != "'=CMD('calc')" {
		t.Fatalf("XLSX B2 = %q, want '=CMD('calc')", cellVal)
	}

	// TypstDriver with mocked BinaryRunner
	var capturedSource string
	typstDrv := report.NewTypstDriver(func(_ context.Context, src string) ([]byte, error) {
		capturedSource = src
		return []byte("%PDF-1.7\n%mock\n"), nil
	})
	pdfBytes, pdfCT, err := typstDrv.Render(ctx, in)
	if err != nil {
		t.Fatalf("TypstDriver.Render: %v", err)
	}
	if pdfCT != "application/pdf" || !bytes.HasPrefix(pdfBytes, []byte("%PDF-")) {
		t.Fatalf("unexpected PDF output: ct=%s len=%d", pdfCT, len(pdfBytes))
	}
	if !strings.Contains(capturedSource, `#image.decode("`) || !strings.Contains(capturedSource, `ACME \"Corp\"`) {
		t.Fatalf("Typst source missing embedded barcode SVG or escaped variable:\n%s", capturedSource)
	}
}

func TestServiceRLSIsolationAndGlobalTemplates(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	env := testkit.NewEnv(t)
	tenA := testkit.CreateTenant(t, ctx, env)
	tenB := testkit.CreateTenant(t, ctx, env)

	logger := obs.NewLogger(io.Discard, 0)
	reg := report.NewDriverRegistry(
		report.CSVDriver{},
		report.XLSXDriver{},
		report.NewTypstDriver(func(_ context.Context, _ string) ([]byte, error) {
			return []byte("%PDF-1.7\n"), nil
		}),
	)

	svc, err := report.NewService(report.ServiceConfig{
		TxManager: env.TxManager,
		Registry:  reg,
		Logger:    logger,
	})
	if err != nil {
		t.Fatalf("report.NewService: %v", err)
	}

	tcA := txmanager.TxContext{
		TenantID:      tenA.ID,
		UserID:        testkit.MustUUIDv7(t),
		TraceID:       testkit.NewTraceID("rep-a"),
		PrincipalType: txmanager.PrincipalUser,
	}
	tcB := txmanager.TxContext{
		TenantID:      tenB.ID,
		UserID:        testkit.MustUUIDv7(t),
		TraceID:       testkit.NewTraceID("rep-b"),
		PrincipalType: txmanager.PrincipalUser,
	}
	tcSys := txmanager.TxContext{
		TenantID:      tenA.ID,
		UserID:        testkit.MustUUIDv7(t),
		TraceID:       testkit.NewTraceID("rep-sys"),
		PrincipalType: txmanager.PrincipalSystem,
	}

	defJSON := sampleDefinitionJSON(t)

	// Tenant cannot create a global template
	_, err = svc.UpsertDefinition(ctx, tcA, report.UpsertDefinitionInput{
		ReportKey:      "global.denied",
		Name:           "Denied",
		DefinitionJSON: defJSON,
		IsActive:       true,
		GlobalTemplate: true,
	})
	if err == nil {
		t.Fatalf("expected permission denied when tenant creates global template")
	}

	// System creates a global template readable by both Tenant A and Tenant B
	globalKey := "global.invoice." + shortID(testkit.MustUUIDv7(t))
	globalDef, err := svc.UpsertDefinition(ctx, tcSys, report.UpsertDefinitionInput{
		ReportKey:      globalKey,
		Name:           "Global Invoice",
		EntityType:     "billing.invoice",
		DefinitionJSON: defJSON,
		IsActive:       true,
		GlobalTemplate: true,
	})
	if err != nil {
		t.Fatalf("System UpsertDefinition global: %v", err)
	}
	if globalDef.TenantID.Valid {
		t.Fatalf("expected NULL tenant_id for global template")
	}

	if _, err := svc.GetDefinitionByKey(ctx, tcB, globalKey, nil); err != nil {
		t.Fatalf("Tenant B GetDefinitionByKey global: %v", err)
	}

	// Tenant A creates its own private template
	privKey := "tenant.a.only." + shortID(testkit.MustUUIDv7(t))
	privDef, err := svc.UpsertDefinition(ctx, tcA, report.UpsertDefinitionInput{
		ReportKey:      privKey,
		Name:           "Tenant A Private",
		DefinitionJSON: defJSON,
		IsActive:       true,
	})
	if err != nil {
		t.Fatalf("Tenant A UpsertDefinition: %v", err)
	}

	// Tenant B cannot read or delete Tenant A's private template
	if _, err := svc.GetDefinitionByID(ctx, tcB, privDef.ID); err == nil {
		t.Fatalf("expected Tenant B to be blocked from reading Tenant A definition")
	}
	if err := svc.DeleteDefinition(ctx, tcB, privDef.ID); err == nil {
		t.Fatalf("expected Tenant B to be blocked from deleting Tenant A definition")
	}

	// Sync RunReport works for Tenant A
	res, err := svc.RunReport(ctx, tcA, report.RunReportInput{
		ReportDefinitionID: privDef.ID,
		OutputFormat:       report.FormatPDF,
		QueryParamsJSON:    []byte(`{"invoice":{"code":"INV-99"},"customer":{"name":"Budi"},"rows":[{"sku":"A1","note":"ok"}]}`),
	})
	if err != nil {
		t.Fatalf("RunReport sync PDF: %v", err)
	}
	if !bytes.HasPrefix(res.InlineContent, []byte("%PDF-")) {
		t.Fatalf("expected PDF bytes from sync RunReport")
	}
}

func TestServiceAsyncRunStoresFileAndNotifies(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	env := testkit.NewEnv(t)
	tenA := testkit.CreateTenant(t, ctx, env)
	tenB := testkit.CreateTenant(t, ctx, env)
	orgA := testkit.CreateOrgUnit(t, ctx, env, txmanager.TxContext{
		TenantID: tenA.ID, UserID: testkit.MustUUIDv7(t), TraceID: testkit.NewTraceID("rep-org"), PrincipalType: txmanager.PrincipalSystem,
	}, "company", "HQ", "HQ", uuid.NullUUID{})
	userA := testkit.CreateUser(t, ctx, env)
	_ = testkit.CreateMembership(t, ctx, env, txmanager.TxContext{
		TenantID: tenA.ID, UserID: testkit.MustUUIDv7(t), TraceID: testkit.NewTraceID("rep-mem"), PrincipalType: txmanager.PrincipalSystem,
	}, userA.ID, uuid.NullUUID{UUID: orgA.ID, Valid: true}, "admin")

	logger := obs.NewLogger(io.Discard, 0)
	drv, err := storage.NewLocalDriver(t.TempDir())
	if err != nil {
		t.Fatalf("NewLocalDriver: %v", err)
	}
	t.Cleanup(func() { _ = drv.Close() })
	fileSvc, err := storage.NewFileService(env.TxManager, drv, logger)
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}

	suffix := shortID(testkit.MustUUIDv7(t))
	queueName := "report_test_" + suffix
	notifyQueue := "report_notify_" + suffix
	jobSvc, err := jobs.New(jobs.Config{
		Pool:              env.Pool,
		Schema:            "core",
		Queues:            map[string]river.QueueConfig{queueName: {MaxWorkers: 2}, notifyQueue: {MaxWorkers: 1}},
		Logger:            logger,
		MaxAttempts:       2,
		FetchCooldown:     10 * time.Millisecond,
		FetchPollInterval: 30 * time.Millisecond,
		TestOnly:          true,
	})
	if err != nil {
		t.Fatalf("jobs.New: %v", err)
	}

	hub := realtime.New(realtime.HubConfig{Logger: logger})
	notifySvc, err := notify.New(notify.ServiceConfig{
		TxManager: env.TxManager,
		Jobs:      jobSvc,
		Hub:       hub,
		QueueName: notifyQueue,
		Logger:    logger,
	})
	if err != nil {
		t.Fatalf("notify.New: %v", err)
	}

	svc, err := report.NewService(report.ServiceConfig{
		TxManager: env.TxManager,
		Storage:   fileSvc,
		Jobs:      jobSvc,
		Notify:    notifySvc,
		Registry: report.NewDriverRegistry(
			report.CSVDriver{},
			report.XLSXDriver{},
			report.NewTypstDriver(func(_ context.Context, _ string) ([]byte, error) {
				return []byte("%PDF-1.7\n%async\n"), nil
			}),
		),
		JobQueue: queueName,
		Logger:   logger,
	})
	if err != nil {
		t.Fatalf("report.NewService: %v", err)
	}
	if err := svc.RegisterWorkers(jobSvc); err != nil {
		t.Fatalf("svc.RegisterWorkers: %v", err)
	}
	if err := jobSvc.Start(ctx); err != nil {
		t.Fatalf("jobSvc.Start: %v", err)
	}
	t.Cleanup(func() { _ = jobSvc.Stop(context.Background()) })

	tcA := txmanager.TxContext{
		TenantID:      tenA.ID,
		UserID:        userA.ID,
		TraceID:       testkit.NewTraceID("rep-async"),
		PrincipalType: txmanager.PrincipalUser,
	}
	tcB := txmanager.TxContext{
		TenantID:      tenB.ID,
		UserID:        testkit.MustUUIDv7(t),
		TraceID:       testkit.NewTraceID("rep-b"),
		PrincipalType: txmanager.PrincipalUser,
	}

	def, err := svc.UpsertDefinition(ctx, tcA, report.UpsertDefinitionInput{
		ReportKey:      "async.pdf." + suffix,
		Name:           "Async PDF",
		DefinitionJSON: sampleDefinitionJSON(t),
		IsActive:       true,
	})
	if err != nil {
		t.Fatalf("UpsertDefinition: %v", err)
	}

	res, err := svc.RunReport(ctx, tcA, report.RunReportInput{
		ReportDefinitionID: def.ID,
		OutputFormat:       report.FormatPDF,
		QueryParamsJSON:    []byte(`{"invoice":{"code":"INV-ASYNC"},"customer":{"name":"Sari"}}`),
		Async:              true,
	})
	if err != nil {
		t.Fatalf("RunReport async: %v", err)
	}
	if res.Run.Status != report.StatusQueued {
		t.Fatalf("initial status = %q, want queued", res.Run.Status)
	}

	deadline := time.Now().Add(10 * time.Second)
	var finalRun = res.Run
	for time.Now().Before(deadline) {
		got, gErr := svc.GetRun(ctx, tcA, res.Run.ID)
		if gErr != nil {
			t.Fatalf("GetRun: %v", gErr)
		}
		finalRun = got
		if got.Status == report.StatusCompleted || got.Status == report.StatusFailed {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if finalRun.Status != report.StatusCompleted || !finalRun.OutputFileID.Valid {
		t.Fatalf("async run did not complete: status=%q err=%q", finalRun.Status, finalRun.ErrorMessage.String)
	}

	// Tenant B cannot see Tenant A's report_run
	if _, err := svc.GetRun(ctx, tcB, finalRun.ID); err == nil {
		t.Fatalf("expected Tenant B to be blocked from reading Tenant A report_run")
	}

	// Verify stored file bytes
	_, rc, err := fileSvc.Download(ctx, tcA, finalRun.OutputFileID.UUID)
	if err != nil {
		t.Fatalf("fileSvc.Download: %v", err)
	}
	defer func() { _ = rc.Close() }()
	blob, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if !bytes.HasPrefix(blob, []byte("%PDF-")) {
		t.Fatalf("unexpected stored PDF bytes: %q", string(blob))
	}
}

func TestRPCHandlerAuthorizationAndRenderBarcode(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	env := testkit.NewEnv(t)
	tenA := testkit.CreateTenant(t, ctx, env)

	svc, err := report.NewService(report.ServiceConfig{
		TxManager: env.TxManager,
		Logger:    obs.NewLogger(io.Discard, 0),
	})
	if err != nil {
		t.Fatalf("report.NewService: %v", err)
	}
	handler, err := report.NewRPCHandler(report.RPCHandlerConfig{
		Service: svc,
		Logger:  obs.NewLogger(io.Discard, 0),
	})
	if err != nil {
		t.Fatalf("report.NewRPCHandler: %v", err)
	}

	// Unauthenticated request -> UNAUTHENTICATED
	_, err = handler.RenderBarcode(ctx, &reportv1.RenderBarcodeRequest{
		Format:  "qr",
		Content: "hello",
		Output:  "svg",
	})
	var ce *errcontract.Error
	if !errors.As(err, &ce) || ce.Code != "UNAUTHENTICATED" {
		t.Fatalf("expected UNAUTHENTICATED, got %v", err)
	}

	// Regular user cannot UpsertReportDefinition -> PERMISSION_DENIED
	regularCtx := iam.WithPrincipal(ctx, iam.Principal{
		UserID:        testkit.MustUUIDv7(t),
		TenantID:      tenA.ID,
		PrincipalType: txmanager.PrincipalUser,
		Roles:         []string{"member"},
		Authenticated: true,
	})
	_, err = handler.UpsertReportDefinition(regularCtx, &reportv1.UpsertReportDefinitionRequest{
		ReportKey:      "rpc.denied",
		Name:           "Denied",
		DefinitionJson: string(sampleDefinitionJSON(t)),
		IsActive:       true,
	})
	if !errors.As(err, &ce) || ce.Code != "PERMISSION_DENIED" {
		t.Fatalf("expected PERMISSION_DENIED for regular user UpsertReportDefinition, got %v", err)
	}

	// Regular user CAN RenderBarcode
	bcResp, err := handler.RenderBarcode(regularCtx, &reportv1.RenderBarcodeRequest{
		Format:  "qr",
		Content: "YGG-BARCODE-1",
		Output:  "svg",
	})
	if err != nil {
		t.Fatalf("RenderBarcode SVG: %v", err)
	}
	if bcResp.GetContentType() != "image/svg+xml" || !strings.Contains(string(bcResp.GetData()), "<svg ") {
		t.Fatalf("unexpected RenderBarcode SVG response")
	}

	// Admin user CAN UpsertReportDefinition and RunReport
	adminCtx := iam.WithPrincipal(ctx, iam.Principal{
		UserID:        testkit.MustUUIDv7(t),
		TenantID:      tenA.ID,
		PrincipalType: txmanager.PrincipalUser,
		Roles:         []string{"admin"},
		Authenticated: true,
	})
	upResp, err := handler.UpsertReportDefinition(adminCtx, &reportv1.UpsertReportDefinitionRequest{
		ReportKey:      "rpc.csv." + shortID(testkit.MustUUIDv7(t)),
		Name:           "RPC CSV",
		DefinitionJson: string(sampleDefinitionJSON(t)),
		IsActive:       true,
	})
	if err != nil {
		t.Fatalf("admin UpsertReportDefinition: %v", err)
	}

	runResp, err := handler.RunReport(adminCtx, &reportv1.RunReportRequest{
		ReportDefinitionId: upResp.GetDefinition().GetId(),
		OutputFormat:       "csv",
		QueryParamsJson:    `{"rows":[{"sku":"X1","note":"ok"}]}`,
	})
	if err != nil {
		t.Fatalf("admin RunReport CSV: %v", err)
	}
	if !strings.Contains(string(runResp.GetInlineContent()), "X1,ok") {
		t.Fatalf("unexpected CSV content: %s", string(runResp.GetInlineContent()))
	}
}
