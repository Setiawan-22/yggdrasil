package storage

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"time"
)

const (
	// File malware scan status persisted on core.files.scan_status.
	ScanStatusPending     = "pending"
	ScanStatusClean       = "clean"
	ScanStatusQuarantined = "quarantined"
	ScanStatusSkipped     = "skipped"

	defaultClamAVTimeout   = 15 * time.Second
	defaultClamAVChunkSize = 64 * 1024
	defaultClamAVMaxBytes  = 50 << 20 // 50 MiB
)

// ScanResult reports the malware scan outcome from a FileScanner driver.
type ScanResult struct {
	Status     string
	ThreatName string
	Engine     string
}

// FileScanner defines Yggdrasil's official pluggable malware/content scanning
// driver interface (K13: noop dev default + optional ClamAV TCP daemon).
type FileScanner interface {
	Name() string
	Scan(ctx context.Context, r io.Reader) (ScanResult, error)
}

// NoopScanner implements FileScanner for local development and tests without a
// ClamAV sidecar, draining the stream and marking payloads clean.
type NoopScanner struct{}

var _ FileScanner = (*NoopScanner)(nil)

// Name returns the driver identifier.
func (NoopScanner) Name() string {
	return "noop"
}

// Scan reads r to EOF and returns ScanStatusClean.
func (NoopScanner) Scan(_ context.Context, r io.Reader) (ScanResult, error) {
	if r == nil {
		return ScanResult{}, errors.New("storage: scan reader is nil")
	}
	if _, err := io.Copy(io.Discard, r); err != nil {
		return ScanResult{}, fmt.Errorf("storage: noop scan read: %w", err)
	}
	return ScanResult{
		Status: ScanStatusClean,
		Engine: "noop",
	}, nil
}

// ClamAVScanner implements FileScanner over clamd's TCP INSTREAM protocol
// without bundling any third-party daemon dependencies.
type ClamAVScanner struct {
	Address   string
	Timeout   time.Duration
	ChunkSize int
	MaxBytes  int64
}

var _ FileScanner = (*ClamAVScanner)(nil)

// Name returns the driver identifier.
func (s *ClamAVScanner) Name() string {
	return "clamav"
}

// Scan streams r over TCP using clamd INSTREAM and returns clean or quarantined.
func (s *ClamAVScanner) Scan(ctx context.Context, r io.Reader) (ScanResult, error) {
	if s == nil {
		return ScanResult{}, errors.New("storage: clamav scanner is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if r == nil {
		return ScanResult{}, errors.New("storage: scan reader is nil")
	}
	addr := strings.TrimSpace(s.Address)
	if addr == "" {
		return ScanResult{}, errors.New("storage: clamav address is required")
	}

	timeout := s.Timeout
	if timeout <= 0 {
		timeout = defaultClamAVTimeout
	}
	chunkSize := s.ChunkSize
	if chunkSize <= 0 {
		chunkSize = defaultClamAVChunkSize
	}
	maxBytes := s.MaxBytes
	if maxBytes <= 0 {
		maxBytes = defaultClamAVMaxBytes
	}

	dialCtx, cancelDial := context.WithTimeout(ctx, timeout)
	defer cancelDial()

	var d net.Dialer
	conn, err := d.DialContext(dialCtx, "tcp", addr)
	if err != nil {
		return ScanResult{}, fmt.Errorf("storage: connect clamav %s: %w", addr, err)
	}
	defer func() { _ = conn.Close() }()

	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	} else {
		_ = conn.SetDeadline(time.Now().Add(timeout))
	}

	if _, err := conn.Write([]byte("zINSTREAM\x00")); err != nil {
		return ScanResult{}, fmt.Errorf("storage: send clamav INSTREAM header: %w", err)
	}

	buf := make([]byte, chunkSize)
	var header [4]byte
	var totalWritten int64

	for {
		n, readErr := r.Read(buf)
		if n > 0 {
			totalWritten += int64(n)
			if totalWritten > maxBytes {
				return ScanResult{}, fmt.Errorf("storage: payload exceeds clamav scan limit (%d bytes)", maxBytes)
			}
			binary.BigEndian.PutUint32(header[:], uint32(n))
			if _, err := conn.Write(header[:]); err != nil {
				return ScanResult{}, fmt.Errorf("storage: write clamav chunk size: %w", err)
			}
			if _, err := conn.Write(buf[:n]); err != nil {
				return ScanResult{}, fmt.Errorf("storage: write clamav chunk data: %w", err)
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return ScanResult{}, fmt.Errorf("storage: read payload for clamav: %w", readErr)
		}
	}

	// Zero-length chunk signals EOF to clamd INSTREAM.
	binary.BigEndian.PutUint32(header[:], 0)
	if _, err := conn.Write(header[:]); err != nil {
		return ScanResult{}, fmt.Errorf("storage: write clamav EOF chunk: %w", err)
	}

	br := bufio.NewReader(conn)
	reply, err := br.ReadString('\x00')
	if err != nil && !errors.Is(err, io.EOF) {
		return ScanResult{}, fmt.Errorf("storage: read clamav reply: %w", err)
	}
	cleanReply := strings.TrimSpace(strings.TrimRight(reply, "\x00\r\n"))
	if cleanReply == "" {
		return ScanResult{}, errors.New("storage: empty reply from clamav")
	}

	if strings.HasSuffix(cleanReply, "OK") {
		return ScanResult{
			Status: ScanStatusClean,
			Engine: "clamav",
		}, nil
	}
	if strings.HasSuffix(cleanReply, "FOUND") {
		threat := cleanReply
		if idx := strings.LastIndex(cleanReply, ":"); idx >= 0 {
			threat = strings.TrimSpace(cleanReply[idx+1:])
		}
		threat = strings.TrimSpace(strings.TrimSuffix(threat, "FOUND"))
		return ScanResult{
			Status:     ScanStatusQuarantined,
			ThreatName: threat,
			Engine:     "clamav",
		}, nil
	}

	return ScanResult{}, fmt.Errorf("storage: clamav scan error: %s", cleanReply)
}
