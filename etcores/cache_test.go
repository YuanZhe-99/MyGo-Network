package etcores

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// archiveTransport serves deterministic ZIP data without network access.
type archiveTransport struct {
	data  []byte
	calls atomic.Int32
}

// RoundTrip counts each download attempt.
func (tr *archiveTransport) RoundTrip(*http.Request) (*http.Response, error) {
	tr.calls.Add(1)
	return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(tr.data)), ContentLength: int64(len(tr.data))}, nil
}

// cacheFixture creates a deterministic pair for the host platform.
func cacheFixture(t *testing.T, dir, content string) (Options, Asset, *archiveTransport) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, name := range []string{"easytier-core", "easytier-cli"} {
		w, err := zw.Create(binaryName(name, runtime.GOOS))
		if err != nil {
			t.Fatal(err)
		}
		if _, err = io.WriteString(w, content+name); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	tr := &archiveTransport{data: buf.Bytes()}
	a := Asset{Tag: PinnedTag, GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, Name: "test.zip", URL: "https://example.invalid/test.zip", SHA256: fmt.Sprintf("%x", sha256.Sum256(tr.data)), Size: int64(buf.Len())}
	return Options{BaseDir: dir, HTTPClient: &http.Client{Transport: tr}}, a, tr
}

// TestCacheIdentityAndRepair checks immutable generations and binary validation.
func TestCacheIdentityAndRepair(t *testing.T) {
	dir := t.TempDir()
	opts, a, tr := cacheFixture(t, dir, "a")
	ensure := func(a Asset) InstalledCore {
		t.Helper()
		c, err := EnsureInstalled(t.Context(), opts, a)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	first := ensure(a)
	other := a
	other.GOARCH = "arm64"
	if a.GOARCH == other.GOARCH {
		other.GOARCH = "amd64"
	}
	foreign := ensure(other)
	if foreign.Dir == first.Dir || ensure(a) != first {
		t.Fatal("mixed target cache hit")
	}
	for _, name := range []string{filepath.Base(first.CoreBinary), filepath.Base(first.CLIBinary), "manifest.json"} {
		if err := os.WriteFile(filepath.Join(first.Dir, name), []byte("corrupt"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, ok := FindInstalled(dir, a.Tag); ok {
			t.Fatal("accepted damaged pair", name)
		}
		repaired := ensure(a)
		if repaired.Dir == first.Dir {
			t.Fatal("overwrote generation")
		}
		first = repaired
	}
	if tr.calls.Load() != 5 {
		t.Fatal(tr.calls.Load())
	}
	opts, b, _ := cacheFixture(t, dir, "b")
	if ensure(b).Dir == first.Dir {
		t.Fatal("aliased different archive")
	}
	if _, err := os.Stat(first.CoreBinary); err != nil {
		t.Fatal(err)
	}
}

// TestDiagnosticCLILease checks local-only discovery, validity and protection during execution.
func TestDiagnosticCLILease(t *testing.T) {
	dir := t.TempDir()
	opts, a, tr := cacheFixture(t, dir, "cli")
	if _, _, ok := AcquireCachedCLI(t.Context(), dir, a.Tag); ok {
		t.Fatal("found absent CLI")
	}
	c, err := EnsureInstalled(t.Context(), opts, a)
	if err != nil {
		t.Fatal(err)
	}
	path, release, ok := AcquireCachedCLI(t.Context(), dir, a.Tag)
	if !ok || path != c.CLIBinary {
		t.Fatal("wrong CLI generation")
	}
	defer release()
	if err = Remove(dir, a.Tag); !errors.Is(err, ErrInUse) {
		t.Fatal(err)
	}
	release()
	if err = os.WriteFile(c.CLIBinary, []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, ok = AcquireCachedCLI(t.Context(), dir, a.Tag); ok || tr.calls.Load() != 1 {
		t.Fatal("accepted or downloaded changed CLI")
	}
	if err = Remove(dir, a.Tag); err != nil {
		t.Fatal(err)
	}
}

// TestLegacyAndLease preserves the original layout until explicit removal is safe.
func TestLegacyAndLease(t *testing.T) {
	dir := t.TempDir()
	opts, a, tr := cacheFixture(t, dir, "legacy")
	a.Name = AssetName(a.GOOS, a.GOARCH, a.Tag)
	if a.Name == "" {
		t.Skip("no official host asset")
	}
	old := filepath.Join(dir, a.Tag)
	if err := os.Mkdir(old, 0700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(map[string]any{"tag": a.Tag, "asset_name": a.Name, "sha256": a.SHA256, "installed_at": 1})
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string][]byte{"manifest.json": data, binaryName("easytier-core", a.GOOS): []byte("core"), binaryName("easytier-cli", a.GOOS): []byte("cli")} {
		if err := os.WriteFile(filepath.Join(old, name), body, 0700); err != nil {
			t.Fatal(err)
		}
	}
	c, release, err := AcquireInstalled(t.Context(), opts, a)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if c.Dir != old || tr.calls.Load() != 0 {
		t.Fatal("legacy cache miss")
	}
	_, second, err := AcquireInstalled(t.Context(), opts, a)
	if err != nil {
		t.Fatal(err)
	}
	defer second()
	release()
	if err := Remove(dir, a.Tag); !errors.Is(err, ErrInUse) {
		t.Fatal(err)
	}
	second()
	if err := Remove(dir, a.Tag); err != nil {
		t.Fatal(err)
	}
}

// TestCacheManifestMismatch rejects parseable but inconsistent metadata.
func TestCacheManifestMismatch(t *testing.T) {
	dir := t.TempDir()
	opts, a, _ := cacheFixture(t, dir, "metadata")
	c, err := Install(t.Context(), opts, a)
	if err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(c.Dir, "manifest.json")
	raw, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"tag", "goos", "goarch", "sha256", "core_sha256", "cli_sha256", "asset_name"} {
		var fields map[string]any
		if err := json.Unmarshal(raw, &fields); err != nil {
			t.Fatal(err)
		}
		fields[key] = "mismatch"
		data, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, data, 0600); err != nil {
			t.Fatal(err)
		}
		if _, ok := findAsset(t.Context(), dir, a); ok {
			t.Fatalf("accepted mismatched %s", key)
		}
	}
}

// TestCacheProcessLock verifies contention across independent process handles.
func TestCacheProcessLock(t *testing.T) {
	const key = "ETCORES_TEST_LOCK_DIR"
	if dir := os.Getenv(key); dir != "" {
		opts, a, tr := cacheFixture(t, dir, "lock")
		ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
		defer cancel()
		if _, err := Install(ctx, opts, a); !errors.Is(err, context.DeadlineExceeded) || tr.calls.Load() != 0 {
			t.Fatalf("contender: %v, downloads %d", err, tr.calls.Load())
		}
		fmt.Println("waiting")
		if _, err := EnsureInstalled(t.Context(), opts, a); err != nil || tr.calls.Load() != 0 {
			t.Fatalf("peer failed to reuse publication: %v, downloads %d", err, tr.calls.Load())
		}
		return
	}
	dir := t.TempDir()
	opts, a, tr := cacheFixture(t, dir, "lock")
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestCacheProcessLock$")
	cmd.Env = append(os.Environ(), key+"="+dir)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	reader := bufio.NewReader(stdout)
	opts.OnProgress = func(Progress) {
		if cmd.Process != nil {
			return
		}
		opts.OnProgress = nil
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		if line, err := reader.ReadString('\n'); err != nil || line != "waiting\n" {
			cancel()
			_ = cmd.Wait()
			t.Fatalf("child: %q %v %s", line, err, stderr.String())
		}
	}
	c, err := Install(ctx, opts, a)
	if cmd.Process == nil {
		t.Fatalf("download did not start: %v", err)
	}
	if err != nil {
		cancel()
	}
	out, readErr := io.ReadAll(reader)
	if waitErr := cmd.Wait(); waitErr != nil || readErr != nil {
		t.Fatalf("peer: %v %v %s %s; install %v", waitErr, readErr, out, stderr.String(), err)
	}
	if err != nil {
		t.Fatal(err)
	}
	if got, err := Install(t.Context(), opts, a); err != nil || got != c || tr.calls.Load() != 1 {
		t.Fatalf("reuse %v %v", got, err)
	}
}

// TestCacheTargetAndSize rejects mismatched sizes and cross-target cache reuse.
func TestCacheTargetAndSize(t *testing.T) {
	dir := t.TempDir()
	opts, a, tr := cacheFixture(t, dir, "target")
	if _, err := EnsureInstalled(t.Context(), opts, a); err != nil {
		t.Fatal(err)
	}
	other := a
	other.GOOS = "windows"
	if a.GOOS == "windows" {
		other.GOOS = "linux"
	}
	if _, err := EnsureInstalled(t.Context(), opts, other); !errors.Is(err, ErrMissingBinaries) {
		t.Fatal(err)
	}
	other.GOARCH = "../escape"
	if _, err := EnsureInstalled(t.Context(), opts, other); !errors.Is(err, ErrInvalidAsset) {
		t.Fatal(err)
	}
	a.Size++
	if _, err := Install(t.Context(), opts, a); !errors.Is(err, ErrChecksumMismatch) {
		t.Fatal(err)
	}
	if tr.calls.Load() != 3 {
		t.Fatal(tr.calls.Load())
	}
}

// fullDisk injects an archive write failure on every platform.
type fullDisk struct{}

// Write simulates a device with no free space.
func (fullDisk) Write([]byte) (int, error) { return 0, syscall.ENOSPC }

// TestCacheFailedDownload checks cancellation and disk errors before publication.
func TestCacheFailedDownload(t *testing.T) {
	dir := t.TempDir()
	opts, a, _ := cacheFixture(t, dir, "old")
	c, err := Install(t.Context(), opts, a)
	if err != nil {
		t.Fatal(err)
	}
	opts, b, _ := cacheFixture(t, dir, "new")
	if _, err := downloadArchive(t.Context(), opts.HTTPClient, b, fullDisk{}, nil); !errors.Is(err, syscall.ENOSPC) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	opts.OnProgress = func(Progress) { cancel() }
	if _, err := Install(ctx, opts, b); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if got, ok := FindInstalled(dir, a.Tag); !ok || got != c {
		t.Fatal("previous installation lost")
	}
}
