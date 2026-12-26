package etcores

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/YuanZhe-99/MyGo-Helper/fsutil"
)

// Keep generations outside the legacy tag tree, which old installers replace.
const cachePrefix = ".etcores-"

// tagLock names the shared lease file outside all removable directories.
func tagLock(base, tag string) string { return filepath.Join(base, cachePrefix+tag+".lock") }

// checkDir rejects symlinks and Windows reparse points at each cache boundary.
func checkDir(dir string) error {
	if link, err := fsutil.IsReparseOrSymlink(dir); err != nil {
		return err
	} else if link {
		return fsutil.ErrSymlink
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return ErrInvalidAsset
	}
	return nil
}

// targetDir resolves a platform directory, checking each component before descending.
func targetDir(base string, a Asset, create bool) (string, error) {
	dir := base
	for _, part := range []string{cachePrefix + a.Tag, a.GOOS + "-" + a.GOARCH} {
		dir = filepath.Join(dir, part)
		if create {
			if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
				return "", err
			}
		}
		if err := checkDir(dir); err != nil {
			return "", err
		}
	}
	return dir, nil
}

// AcquireInstalled ensures the requested archive is installed and leases its tag.
// Call the idempotent release function after the child process and CLI have exited.
// Only cooperating callers using this API retain protection from explicit Remove.
func AcquireInstalled(ctx context.Context, opts Options, a Asset) (InstalledCore, func(), error) {
	if a.GOOS == "" {
		a.GOOS = runtime.GOOS
	}
	if a.GOARCH == "" {
		a.GOARCH = runtime.GOARCH
	}
	if !validateAsset(a) {
		return InstalledCore{}, nil, ErrInvalidAsset
	}
	a.SHA256 = strings.ToLower(a.SHA256)
	if err := ctx.Err(); err != nil {
		return InstalledCore{}, nil, err
	}
	base, err := resolveBaseDir(opts.BaseDir)
	if err != nil {
		return InstalledCore{}, nil, err
	}
	if err := os.MkdirAll(base, 0700); err != nil {
		return InstalledCore{}, nil, err
	}
	if err := checkDir(base); err != nil {
		return InstalledCore{}, nil, err
	}
	release, err := cacheLock(ctx, tagLock(base, a.Tag), false, true)
	if err != nil {
		return InstalledCore{}, nil, err
	}
	keep := false
	defer func() {
		if !keep {
			release()
		}
	}()
	c, err := ensureAsset(ctx, base, opts, a)
	if err != nil {
		return InstalledCore{}, nil, err
	}
	keep = true
	return c, release, nil
}

// ensureAsset serializes identical downloads and rechecks after a competing install.
func ensureAsset(ctx context.Context, base string, opts Options, a Asset) (InstalledCore, error) {
	if c, ok := findAsset(ctx, base, a); ok {
		return c, nil
	}
	dir, err := targetDir(base, a, true)
	if err != nil {
		return InstalledCore{}, err
	}
	unlock, err := cacheLock(ctx, filepath.Join(dir, a.SHA256+".lock"), true, true)
	if err != nil {
		return InstalledCore{}, err
	}
	defer unlock()
	if c, ok := findAsset(ctx, base, a); ok {
		return c, nil
	}
	if err := ctx.Err(); err != nil {
		return InstalledCore{}, err
	}
	tmp, err := os.MkdirTemp(dir, ".install-*")
	if err != nil {
		return InstalledCore{}, err
	}
	defer os.RemoveAll(tmp)
	m := installManifest{Tag: a.Tag, AssetName: a.Name, SHA256: a.SHA256, GOOS: a.GOOS, GOARCH: a.GOARCH}
	if err := stageArchive(ctx, opts, a, tmp, &m); err != nil {
		return InstalledCore{}, err
	}
	m.InstalledAt = time.Now().Unix()
	if err := fsutil.WriteJSON(filepath.Join(tmp, "manifest.json"), m); err != nil {
		return InstalledCore{}, err
	}
	dst := filepath.Join(dir, a.SHA256+"-"+strings.TrimPrefix(filepath.Base(tmp), ".install-"))
	if err := ctx.Err(); err != nil {
		return InstalledCore{}, err
	}
	if err := os.Rename(tmp, dst); err != nil {
		return InstalledCore{}, err
	}
	return corePaths(dst, a), nil
}

// stageArchive closes and removes the verified temporary ZIP before publication.
func stageArchive(ctx context.Context, opts Options, a Asset, tmp string, m *installManifest) error {
	name := filepath.Join(tmp, "download.zip")
	f, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer func() {
		if f != nil {
			_ = f.Close()
		}
	}()
	n, err := downloadArchive(ctx, opts.HTTPClient, a, f, opts.OnProgress)
	if err != nil {
		return err
	}
	m.ArchiveSize = n
	if err := f.Sync(); err != nil {
		return err
	}
	if err := unpackArchive(ctx, f, n, tmp, m); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	f = nil
	return os.Remove(name)
}

// corePaths constructs the two target executable paths in a generation.
func corePaths(dir string, a Asset) InstalledCore {
	return InstalledCore{Tag: a.Tag, Dir: dir, CoreBinary: filepath.Join(dir, binaryName("easytier-core", a.GOOS)), CLIBinary: filepath.Join(dir, binaryName("easytier-cli", a.GOOS))}
}

// findAsset accepts an empty digest only for host discovery by tag.
func findAsset(ctx context.Context, base string, a Asset) (InstalledCore, bool) {
	return findGeneration(ctx, base, a, false)
}

// AcquireCachedCLI leases a local CLI for explicit diagnostics without downloading or repairing.
// The CLI must have a matching binary digest. Call release after the command exits.
func AcquireCachedCLI(ctx context.Context, base, tag string) (path string, release func(), ok bool) {
	if ctx == nil || ctx.Err() != nil || !supportedTagRe.MatchString(tag) || !fsutil.SafePathComponent(tag) {
		return "", nil, false
	}
	base, err := resolveBaseDir(base)
	if err != nil || checkDir(base) != nil {
		return "", nil, false
	}
	a := Asset{Tag: tag, GOOS: runtime.GOOS, GOARCH: runtime.GOARCH}
	if _, err = targetDir(base, a, false); err != nil {
		return "", nil, false
	}
	release, err = cacheLock(ctx, tagLock(base, tag), false, false)
	if err != nil {
		return "", nil, false
	}
	c, ok := findGeneration(ctx, base, a, true)
	if !ok || ctx.Err() != nil {
		release()
		return "", nil, false
	}
	return c.CLIBinary, release, true
}

// findGeneration verifies only the executable being leased for a CLI-only lookup.
func findGeneration(ctx context.Context, base string, a Asset, cliOnly bool) (InstalledCore, bool) {
	if checkDir(base) != nil {
		return InstalledCore{}, false
	}
	var best InstalledCore
	var latest time.Time
	if dir, err := targetDir(base, a, false); err == nil {
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			if ctx.Err() != nil {
				return InstalledCore{}, false
			}
			digest, _, ok := strings.Cut(e.Name(), "-")
			if !ok || !e.IsDir() || len(digest) != 64 || (a.SHA256 != "" && digest != a.SHA256) {
				continue
			}
			info, err := e.Info()
			if err != nil || !info.ModTime().After(latest) {
				continue
			}
			c := corePaths(filepath.Join(dir, e.Name()), a)
			m, ok := readManifest(c, a)
			if !ok || m.SHA256 != digest || m.GOOS != a.GOOS || m.GOARCH != a.GOARCH {
				continue
			}
			if m.ArchiveSize <= 0 || m.ArchiveSize > MaxAssetBytes || (a.Size > 0 && a.Size != m.ArchiveSize) {
				continue
			}
			if (cliOnly || matchesBinary(ctx, c.CoreBinary, m.CoreSHA256)) && matchesBinary(ctx, c.CLIBinary, m.CLISHA256) {
				if a.SHA256 != "" {
					return c, true
				}
				best = c
				latest = info.ModTime()
			}
		}
	}
	if best.Dir != "" {
		return best, true
	}
	if cliOnly {
		return InstalledCore{}, false
	}
	// Original manifests lack binary hashes and identify their platform by archive name.
	c := corePaths(filepath.Join(base, a.Tag), a)
	m, ok := readManifest(c, a)
	if !ok || m.GOOS != "" || m.GOARCH != "" || m.CoreSHA256 != "" || m.CLISHA256 != "" || m.AssetName == "" || m.AssetName != AssetName(a.GOOS, a.GOARCH, a.Tag) {
		return InstalledCore{}, false
	}
	return c, true
}

// readManifest checks provenance and both regular nonempty executables.
func readManifest(c InstalledCore, a Asset) (installManifest, bool) {
	var m installManifest
	name := filepath.Join(c.Dir, "manifest.json")
	if checkDir(c.Dir) != nil || !isRegularNoSymlink(name) {
		return m, false
	}
	data, err := fsutil.ReadRegularFileLimited(name, 64<<10)
	if err != nil || json.Unmarshal(data, &m) != nil || m.Tag != a.Tag || len(m.SHA256) != 64 || (a.SHA256 != "" && a.SHA256 != m.SHA256) || (a.Name != "" && a.Name != m.AssetName) {
		return m, false
	}
	if _, err := hex.DecodeString(m.SHA256); err != nil {
		return m, false
	}
	for _, p := range []string{c.CoreBinary, c.CLIBinary} {
		if !isRegularNoSymlink(p) {
			return m, false
		}
		fi, err := os.Lstat(p)
		if err != nil || fi.Size() <= 0 || fi.Size() > MaxAssetBytes || (runtime.GOOS != "windows" && a.GOOS != "windows" && fi.Mode()&0100 == 0) {
			return m, false
		}
	}
	return m, true
}

// contextReader checks cancellation between bounded reads of local files.
type contextReader struct {
	ctx context.Context
	r   io.Reader
}

// Read stops copying when the install context expires.
func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}

// matchesBinary validates a cached executable without buffering its contents.
func matchesBinary(ctx context.Context, name, digest string) bool {
	if len(digest) != 64 {
		return false
	}
	f, err := os.Open(name)
	if err != nil {
		return false
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(contextReader{ctx, f}, MaxAssetBytes+1))
	return err == nil && n <= MaxAssetBytes && hex.EncodeToString(h.Sum(nil)) == digest
}
