package storage_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/storage"
	"github.com/Setiawan-22/yggdrasil/kernel/testkit"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
)

func makePNGBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: 30, G: 120, B: 220, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return buf.Bytes()
}

func startMockClamAV(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen mock clamd: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer func() { _ = c.Close() }()
				br := bufio.NewReader(c)
				cmd, err := br.ReadString('\x00')
				if err != nil || !strings.HasPrefix(cmd, "zINSTREAM") {
					_, _ = c.Write([]byte("UNKNOWN COMMAND\x00"))
					return
				}

				var payload bytes.Buffer
				var lenBuf [4]byte
				for {
					if _, err := io.ReadFull(br, lenBuf[:]); err != nil {
						return
					}
					n := binary.BigEndian.Uint32(lenBuf[:])
					if n == 0 {
						break
					}
					chunk := make([]byte, n)
					if _, err := io.ReadFull(br, chunk); err != nil {
						return
					}
					payload.Write(chunk)
				}

				if bytes.Contains(payload.Bytes(), []byte("EICAR-TEST-SIGNATURE")) {
					_, _ = c.Write([]byte("stream: Eicar-Test-Signature FOUND\x00"))
				} else {
					_, _ = c.Write([]byte("stream: OK\x00"))
				}
			}(conn)
		}
	}()

	return ln.Addr().String()
}

func TestClamAVScannerNoopAndThumbnailer(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// NoopScanner default.
	noopRes, err := (storage.NoopScanner{}).Scan(ctx, strings.NewReader("clean bytes"))
	if err != nil || noopRes.Status != storage.ScanStatusClean {
		t.Fatalf("NoopScanner = (%+v, %v), want clean", noopRes, err)
	}

	// Mock ClamAV TCP INSTREAM.
	addr := startMockClamAV(t)
	scanner := &storage.ClamAVScanner{Address: addr, Timeout: 3 * time.Second}

	cleanRes, err := scanner.Scan(ctx, strings.NewReader("benign attachment data"))
	if err != nil || cleanRes.Status != storage.ScanStatusClean {
		t.Fatalf("ClamAV clean scan = (%+v, %v)", cleanRes, err)
	}

	virusRes, err := scanner.Scan(ctx, strings.NewReader("X5O!P%@AP[4\\PZX54(P^)7CC)7}$EICAR-TEST-SIGNATURE!$H+H*"))
	if err != nil || virusRes.Status != storage.ScanStatusQuarantined || !strings.Contains(virusRes.ThreatName, "Eicar") {
		t.Fatalf("ClamAV infected scan = (%+v, %v)", virusRes, err)
	}

	// Thumbnail generation preserves aspect ratio.
	pngData := makePNGBytes(t, 400, 200)
	thumbBytes, thumbMIME, err := storage.GenerateThumbnail(bytes.NewReader(pngData), "image/png", 100, 100)
	if err != nil || thumbMIME != "image/png" {
		t.Fatalf("GenerateThumbnail: (%q, %v)", thumbMIME, err)
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(thumbBytes))
	if err != nil {
		t.Fatalf("decode generated thumbnail: %v", err)
	}
	if cfg.Width != 100 || cfg.Height != 50 {
		t.Fatalf("thumbnail dimensions = %dx%d, want 100x50", cfg.Width, cfg.Height)
	}
}

func TestFilePipelineProcessSignedURLAndQuarantineBlock(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	env := testkit.NewEnv(t)
	tenA := testkit.CreateTenant(t, ctx, env)
	tenB := testkit.CreateTenant(t, ctx, env)

	drv, err := storage.NewLocalDriver(t.TempDir())
	if err != nil {
		t.Fatalf("NewLocalDriver: %v", err)
	}
	t.Cleanup(func() { _ = drv.Close() })
	logger := obs.NewLogger(io.Discard, 0)
	fileSvc, err := storage.NewFileService(env.TxManager, drv, logger)
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}

	clamAddr := startMockClamAV(t)
	fileSvc.SetScanner(&storage.ClamAVScanner{Address: clamAddr, Timeout: 3 * time.Second})

	tcA := txmanager.TxContext{
		TenantID:      tenA.ID,
		UserID:        testkit.MustUUIDv7(t),
		TraceID:       testkit.NewTraceID("pipe-a"),
		PrincipalType: txmanager.PrincipalUser,
	}

	// 1. Clean PNG gets scanned -> clean + thumbnail generated.
	pngBytes := makePNGBytes(t, 240, 120)
	uploaded, err := fileSvc.Upload(ctx, tcA, storage.UploadInput{
		Filename: "diagram.png",
		MimeType: "image/png",
		Reader:   bytes.NewReader(pngBytes),
	})
	if err != nil {
		t.Fatalf("Upload png: %v", err)
	}

	processed, err := fileSvc.ProcessFile(ctx, tcA, uploaded.ID, 64, 64)
	if err != nil {
		t.Fatalf("ProcessFile clean png: %v", err)
	}
	if processed.ScanStatus != storage.ScanStatusClean || !processed.ScannedAt.Valid || !processed.ThumbnailObjectKey.Valid {
		t.Fatalf("expected clean scan + thumbnail, got scan=%q thumb=%+v", processed.ScanStatus, processed.ThumbnailObjectKey)
	}

	// 2. Signed URL enforcement: valid tenant succeeds, wrong tenant and expired token rejected.
	now := time.Unix(1735689600, 0).UTC()
	signer, err := storage.NewURLSigner([]byte("ygg-signed-url-secret-material-32"), func() time.Time { return now })
	if err != nil {
		t.Fatalf("NewURLSigner: %v", err)
	}

	thumbToken, err := signer.Sign(tenA.ID, processed.ID, storage.VariantThumbnail, 5*time.Minute)
	if err != nil {
		t.Fatalf("Sign thumbnail: %v", err)
	}
	if _, err := signer.Verify(thumbToken, tenB.ID); err == nil {
		t.Fatal("expected cross-tenant Verify to fail")
	}

	handler := storage.ServeSignedDownloadHTTP(fileSvc, signer, logger)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Test-As-TenantB") == "1" {
			p := iam.Principal{
				UserID: testkit.MustUUIDv7(t), TenantID: tenB.ID, Authenticated: true, PrincipalType: txmanager.PrincipalUser,
			}
			r = r.WithContext(iam.WithPrincipal(r.Context(), p))
		}
		handler.ServeHTTP(w, r)
	}))
	defer srv.Close()

	okURL, _ := signer.SignURL(srv.URL+"/download", tenA.ID, processed.ID, storage.VariantThumbnail, 5*time.Minute)
	resp, err := srv.Client().Get(okURL)
	if err != nil {
		t.Fatalf("GET signed thumbnail: %v", err)
	}
	thumbBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || len(thumbBody) == 0 {
		t.Fatalf("GET signed thumbnail status=%d len=%d", resp.StatusCode, len(thumbBody))
	}

	// Cross-tenant authenticated caller cannot download Tenant A's signed token.
	crossReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, okURL, nil)
	crossReq.Header.Set("X-Test-As-TenantB", "1")
	crossResp, err := srv.Client().Do(crossReq)
	if err != nil {
		t.Fatalf("GET cross-tenant signed url: %v", err)
	}
	_ = crossResp.Body.Close()
	if crossResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 Forbidden for cross-tenant signed download, got %d", crossResp.StatusCode)
	}

	// 3. Infected upload gets quarantined and Download / Signed URL are blocked.
	infected, err := fileSvc.Upload(ctx, tcA, storage.UploadInput{
		Filename: "malware.txt",
		MimeType: "text/plain",
		Reader:   strings.NewReader("payload EICAR-TEST-SIGNATURE end"),
	})
	if err != nil {
		t.Fatalf("Upload infected: %v", err)
	}
	procBad, err := fileSvc.ProcessFile(ctx, tcA, infected.ID, 64, 64)
	if err != nil {
		t.Fatalf("ProcessFile infected: %v", err)
	}
	if procBad.ScanStatus != storage.ScanStatusQuarantined {
		t.Fatalf("expected ScanStatusQuarantined, got %q", procBad.ScanStatus)
	}
	_, _, dlErr := fileSvc.Download(ctx, tcA, infected.ID)
	var ce *errcontract.Error
	if !errors.As(dlErr, &ce) || ce.Code != "PERMISSION_DENIED" {
		t.Fatalf("expected quarantined Download to fail with PERMISSION_DENIED, got %v", dlErr)
	}

	badURL, _ := signer.SignURL(srv.URL+"/download", tenA.ID, infected.ID, storage.VariantOriginal, 5*time.Minute)
	badResp, err := srv.Client().Get(badURL)
	if err != nil {
		t.Fatalf("GET quarantined signed url: %v", err)
	}
	_ = badResp.Body.Close()
	if badResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 Forbidden for quarantined signed download, got %d", badResp.StatusCode)
	}

	// Expired token is rejected.
	now = now.Add(10 * time.Minute)
	if _, err := signer.Verify(thumbToken, tenA.ID); err == nil {
		t.Fatal("expected expired token Verify to fail")
	}
}
