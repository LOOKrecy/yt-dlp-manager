package updater

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func buildMinimalPE(size int, machine uint16) []byte {
	if size < 256 {
		size = 256
	}
	buf := make([]byte, size)
	buf[0] = 'M'
	buf[1] = 'Z'
	const peOffset = 0x80
	binary.LittleEndian.PutUint32(buf[60:64], peOffset)
	buf[peOffset] = 'P'
	buf[peOffset+1] = 'E'
	buf[peOffset+2] = 0
	buf[peOffset+3] = 0
	binary.LittleEndian.PutUint16(buf[peOffset+4:peOffset+6], machine)
	return buf
}

func currentArchMachine() uint16 {
	switch runtime.GOARCH {
	case "arm64":
		return 0xAA64
	case "386":
		return 0x014c
	default:
		return 0x8664
	}
}

func TestParseSHA256Sums(t *testing.T) {
	validHash := strings.Repeat("a1", 32)
	content := fmt.Sprintf("# comment\n%s  yt-dlp-manager.exe\n%s *yt-dlp-manager-v0.2.0-windows-amd64.zip\n",
		validHash, strings.Repeat("b2", 32))

	got, err := ParseSHA256Sums(content, "yt-dlp-manager.exe")
	if err != nil || got != validHash {
		t.Fatalf("ParseSHA256Sums = (%q, %v); want (%q, nil)", got, err, validHash)
	}

	gotZip, err := ParseSHA256Sums(content, "yt-dlp-manager-v0.2.0-windows-amd64.zip")
	if err != nil || gotZip != strings.Repeat("b2", 32) {
		t.Fatalf("ParseSHA256Sums zip = (%q, %v)", gotZip, err)
	}

	if _, err := ParseSHA256Sums(content, "missing.exe"); err == nil {
		t.Fatalf("expected error for missing asset")
	}
	if _, err := ParseSHA256Sums("short  yt-dlp-manager.exe\n", "yt-dlp-manager.exe"); err == nil {
		t.Fatalf("expected error for short hash")
	}
}

func TestVerifyWindowsPE(t *testing.T) {
	dir := t.TempDir()

	goodPath := filepath.Join(dir, "good.exe")
	if err := os.WriteFile(goodPath, buildMinimalPE(512, currentArchMachine()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := VerifyWindowsPE(goodPath); err != nil {
		t.Fatalf("expected valid PE to pass, got: %v", err)
	}

	badPath := filepath.Join(dir, "bad.exe")
	if err := os.WriteFile(badPath, []byte("not a PE binary at all"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := VerifyWindowsPE(badPath); err == nil {
		t.Fatalf("expected non-PE file to fail VerifyWindowsPE")
	}

	wrongArchPath := filepath.Join(dir, "wrong-arch.exe")
	if err := os.WriteFile(wrongArchPath, buildMinimalPE(512, 0x9999), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := VerifyWindowsPE(wrongArchPath); err == nil {
		t.Fatalf("expected wrong architecture PE to fail VerifyWindowsPE")
	}
}

func TestApplyUpdateSuccessAndRollbackProtection(t *testing.T) {
	goodBin := buildMinimalPE(2048, currentArchMachine())
	goodSum := sha256.Sum256(goodBin)
	goodHash := hex.EncodeToString(goodSum[:])

	corruptBin := []byte("corrupted-not-a-pe-file-payload-padding-padding-padding")
	corruptSum := sha256.Sum256(corruptBin)
	corruptHash := hex.EncodeToString(corruptSum[:])

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/good.exe":
			_, _ = w.Write(goodBin)
		case "/good-sums.txt":
			_, _ = fmt.Fprintf(w, "%s  yt-dlp-manager.exe\n", goodHash)
		case "/bad-sums.txt":
			_, _ = fmt.Fprintf(w, "%s  yt-dlp-manager.exe\n", strings.Repeat("0", 64))
		case "/corrupt.exe":
			_, _ = w.Write(corruptBin)
		case "/corrupt-sums.txt":
			_, _ = fmt.Fprintf(w, "%s  yt-dlp-manager.exe\n", corruptHash)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	origContent := []byte("ORIGINAL-BINARY-V1")

	// 1. Checksum mismatch must NOT touch original executable
	dir1 := t.TempDir()
	exe1 := filepath.Join(dir1, "yt-dlp-manager.exe")
	if err := os.WriteFile(exe1, origContent, 0o755); err != nil {
		t.Fatal(err)
	}
	err := ApplyUpdate(context.Background(), ApplyOptions{
		AssetName:      "yt-dlp-manager.exe",
		AssetURL:       srv.URL + "/good.exe",
		AssetSize:      int64(len(goodBin)),
		ChecksumURL:    srv.URL + "/bad-sums.txt",
		TargetExePath:  exe1,
		SkipSelfCheck:  true,
		SkipRestart:    true,
		AllowLocalHTTP: true,
		MinSizeBytes:   256,
	})
	if err == nil {
		t.Fatalf("expected checksum mismatch error")
	}
	after1, _ := os.ReadFile(exe1)
	if string(after1) != string(origContent) {
		t.Fatalf("original executable was modified on checksum mismatch")
	}

	// 2. Non-PE file (even with matching SHA-256) must NOT touch original executable
	dir2 := t.TempDir()
	exe2 := filepath.Join(dir2, "yt-dlp-manager.exe")
	if err := os.WriteFile(exe2, origContent, 0o755); err != nil {
		t.Fatal(err)
	}
	err = ApplyUpdate(context.Background(), ApplyOptions{
		AssetName:      "yt-dlp-manager.exe",
		AssetURL:       srv.URL + "/corrupt.exe",
		AssetSize:      int64(len(corruptBin)),
		ChecksumURL:    srv.URL + "/corrupt-sums.txt",
		TargetExePath:  exe2,
		SkipSelfCheck:  true,
		SkipRestart:    true,
		AllowLocalHTTP: true,
		MinSizeBytes:   16,
	})
	if err == nil {
		t.Fatalf("expected PE verification error")
	}
	after2, _ := os.ReadFile(exe2)
	if string(after2) != string(origContent) {
		t.Fatalf("original executable was modified on invalid PE")
	}

	// 3. Valid PE + valid SHA-256 swaps cleanly and preserves .old backup
	dir3 := t.TempDir()
	exe3 := filepath.Join(dir3, "yt-dlp-manager.exe")
	if err := os.WriteFile(exe3, origContent, 0o755); err != nil {
		t.Fatal(err)
	}
	var stages []string
	err = ApplyUpdate(context.Background(), ApplyOptions{
		AssetName:      "yt-dlp-manager.exe",
		AssetURL:       srv.URL + "/good.exe",
		AssetSize:      int64(len(goodBin)),
		ChecksumURL:    srv.URL + "/good-sums.txt",
		TargetExePath:  exe3,
		SkipSelfCheck:  true,
		SkipRestart:    true,
		AllowLocalHTTP: true,
		MinSizeBytes:   256,
		OnProgress: func(ev ProgressEvent) {
			stages = append(stages, ev.Stage)
		},
	})
	if err != nil {
		t.Fatalf("expected valid update to succeed, got: %v", err)
	}
	after3, _ := os.ReadFile(exe3)
	if len(after3) != len(goodBin) {
		t.Fatalf("updated binary length = %d, want %d", len(after3), len(goodBin))
	}
	oldBackup, err := os.ReadFile(exe3 + OldBinarySuffix)
	if err != nil || string(oldBackup) != string(origContent) {
		t.Fatalf("expected .old backup with original binary, err=%v", err)
	}
	if len(stages) == 0 {
		t.Fatalf("expected progress stages to be emitted")
	}

	CleanupOldBinary(exe3)
	if _, err := os.Stat(exe3 + OldBinarySuffix); !os.IsNotExist(err) {
		t.Fatalf("expected CleanupOldBinary to remove .old file")
	}
}
