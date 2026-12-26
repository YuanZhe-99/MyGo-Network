package etcores

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
)

func TestPinnedAssetsComplete(t *testing.T) {
	targets := [][2]string{
		{"windows", "amd64"},
		{"windows", "arm64"},
		{"linux", "amd64"},
		{"linux", "arm64"},
		{"darwin", "amd64"},
		{"darwin", "arm64"},
	}
	for _, pair := range targets {
		a, ok := PinnedAsset(pair[0], pair[1])
		if !ok {
			t.Fatalf("missing pinned asset for %s/%s", pair[0], pair[1])
		}
		if a.Tag != PinnedTag || len(a.SHA256) != 64 || a.Name != AssetName(pair[0], pair[1], PinnedTag) {
			t.Errorf("invalid pinned asset %+v", a)
		}
	}
	if len(AllPinnedAssets()) != 6 {
		t.Fatalf("AllPinnedAssets() = %d, want 6", len(AllPinnedAssets()))
	}
}

func TestInstallVerifyEnsureAndFailureSafety(t *testing.T) {
	coreName := binaryName("easytier-core", runtime.GOOS)
	cliName := binaryName("easytier-cli", runtime.GOOS)

	makeZip := func(files map[string][]byte) ([]byte, string) {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		for name, body := range files {
			w, err := zw.Create(name)
			if err != nil {
				t.Fatalf("zip.Create(%q): %v", name, err)
			}
			_, _ = w.Write(body)
		}
		if err := zw.Close(); err != nil {
			t.Fatalf("zip.Close: %v", err)
		}
		sum := sha256.Sum256(buf.Bytes())
		return buf.Bytes(), hex.EncodeToString(sum[:])
	}

	goodZip, goodSum := makeZip(map[string][]byte{
		"easytier-dist/" + coreName: []byte("fake-core-bin"),
		"easytier-dist/" + cliName:  []byte("fake-cli-bin"),
		"easytier-dist/README.txt":  []byte("ignored"),
	})
	missingCLIZip, missingCLISum := makeZip(map[string][]byte{
		"easytier-dist/" + coreName: []byte("only-core"),
	})
	slipZip, slipSum := makeZip(map[string][]byte{
		"../../evil/" + coreName: []byte("slip"),
		cliName:                  []byte("cli"),
	})

	var downloads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		downloads.Add(1)
		payload := goodZip
		switch r.URL.Path {
		case "/missing":
			payload = missingCLIZip
		case "/slip":
			payload = slipZip
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	baseDir := filepath.Join(t.TempDir(), "cores")

	// 1. Checksum mismatch leaves nothing installed.
	badAsset := Asset{
		Tag:    PinnedTag,
		GOOS:   runtime.GOOS,
		GOARCH: runtime.GOARCH,
		Name:   "test.zip",
		URL:    srv.URL + "/bad",
		SHA256: "0000000000000000000000000000000000000000000000000000000000000000",
	}
	if _, err := Install(context.Background(), Options{BaseDir: baseDir, HTTPClient: srv.Client()}, badAsset); !errors.Is(err, ErrChecksumMismatch) {
		t.Fatalf("expected ErrChecksumMismatch, got %v", err)
	}
	if got := Installed(baseDir); len(got) != 0 {
		t.Fatalf("checksum failure left cores on disk: %+v", got)
	}

	// 2. Missing CLI binary leaves nothing installed.
	missingAsset := Asset{Tag: PinnedTag, GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, Name: "missing.zip", URL: srv.URL + "/missing", SHA256: missingCLISum}
	if _, err := Install(context.Background(), Options{BaseDir: baseDir, HTTPClient: srv.Client()}, missingAsset); !errors.Is(err, ErrMissingBinaries) {
		t.Fatalf("expected ErrMissingBinaries, got %v", err)
	}

	// 3. Zip-Slip path rejected cleanly.
	slipAsset := Asset{Tag: PinnedTag, GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, Name: "slip.zip", URL: srv.URL + "/slip", SHA256: slipSum}
	if _, err := Install(context.Background(), Options{BaseDir: baseDir, HTTPClient: srv.Client()}, slipAsset); err == nil {
		t.Fatal("expected Zip-Slip archive to be rejected")
	}

	// 4. Valid archive downloads, verifies, installs atomically, reports progress.
	downloads.Store(0)
	var lastProg Progress
	goodAsset := Asset{
		Tag:    PinnedTag,
		GOOS:   runtime.GOOS,
		GOARCH: runtime.GOARCH,
		Name:   "good.zip",
		URL:    srv.URL + "/good",
		SHA256: goodSum,
		Size:   int64(len(goodZip)),
	}
	core, err := EnsureInstalled(context.Background(), Options{
		BaseDir:    baseDir,
		HTTPClient: srv.Client(),
		OnProgress: func(p Progress) { lastProg = p },
	}, goodAsset)
	if err != nil {
		t.Fatalf("EnsureInstalled failed: %v", err)
	}
	if lastProg.Downloaded != int64(len(goodZip)) {
		t.Fatalf("progress = %+v, want %d bytes", lastProg, len(goodZip))
	}
	if _, err := os.Stat(core.CoreBinary); err != nil {
		t.Fatalf("CoreBinary missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(core.Dir, "README.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unwanted README.txt should not be unpacked")
	}

	// 5. Second EnsureInstalled reuses cache without re-downloading.
	if _, err := EnsureInstalled(context.Background(), Options{BaseDir: baseDir, HTTPClient: srv.Client()}, goodAsset); err != nil {
		t.Fatalf("cached EnsureInstalled failed: %v", err)
	}
	if downloads.Load() != 1 {
		t.Fatalf("expected 1 download total, got %d", downloads.Load())
	}

	// 6. Remove cleans up cleanly.
	if err := Remove(baseDir, PinnedTag); err != nil {
		t.Fatalf("Remove failed: %v", err)
	}
	if len(Installed(baseDir)) != 0 {
		t.Fatal("expected 0 cores after Remove")
	}
}
