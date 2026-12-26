// Package etcores provides Kyokai-style on-demand downloading, SHA-256
// verification, and atomic shared per-user installation of official EasyTier
// core binaries (easytier-core and easytier-cli).
//
// Notes: Nothing is ever downloaded automatically on import or startup; callers
// must explicitly invoke EnsureInstalled or Install on demand.
package etcores

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/YuanZhe-99/MyGo-Helper/fsutil"
)

const (
	// PinnedTag is the verified official EasyTier release tag pinned by MyGo-Network.
	PinnedTag = "v2.7.2"
	// CoresSubdir is the directory name holding versioned EasyTier core folders.
	CoresSubdir = "cores"
	// MaxAssetBytes bounds the archive and each extracted file (200 MiB).
	MaxAssetBytes = 200 << 20
)

var (
	// ErrUnsupportedTarget reports an OS/architecture without a pinned EasyTier desktop archive.
	ErrUnsupportedTarget = errors.New("etcores: unsupported OS/architecture for official EasyTier archive")
	// ErrInvalidAsset reports an invalid release tag, URL, or SHA-256 digest.
	ErrInvalidAsset = errors.New("etcores: invalid EasyTier release asset")
	// ErrChecksumMismatch reports that a downloaded archive did not match its pinned SHA-256 digest.
	ErrChecksumMismatch = errors.New("etcores: downloaded archive SHA-256 checksum mismatch")
	// ErrMissingBinaries reports that an archive lacked easytier-core or easytier-cli.
	ErrMissingBinaries = errors.New("etcores: archive missing easytier-core or easytier-cli")

	supportedTagRe = regexp.MustCompile(`^v2\.[67]\.\d+$`)
	targetPartRe   = regexp.MustCompile(`^[a-z0-9_]{1,32}$`)
)

// Asset describes one verifiable official EasyTier release archive.
type Asset struct {
	Tag    string `json:"tag"`
	GOOS   string `json:"goos"`
	GOARCH string `json:"goarch"`
	Name   string `json:"name"`
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// InstalledCore describes one verified EasyTier release unpacked on disk.
type InstalledCore struct {
	Tag        string `json:"tag"`
	Dir        string `json:"dir"`
	CoreBinary string `json:"core_binary"`
	CLIBinary  string `json:"cli_binary"`
}

// Progress reports incremental download byte progress to callers.
type Progress struct {
	Downloaded int64
	Total      int64
}

// Options configures on-demand core installation.
type Options struct {
	BaseDir    string
	HTTPClient *http.Client
	OnProgress func(Progress)
}

// installManifest records installation provenance inside each verified tag folder.
type installManifest struct {
	Tag         string `json:"tag"`
	AssetName   string `json:"asset_name"`
	SHA256      string `json:"sha256"`
	InstalledAt int64  `json:"installed_at"`
	ArchiveSize int64  `json:"archive_size"`
	GOOS        string `json:"goos"`
	GOARCH      string `json:"goarch"`
	CoreSHA256  string `json:"core_sha256"`
	CLISHA256   string `json:"cli_sha256"`
}

// pinnedAssets holds the official EasyTier v2.7.2 archive URLs and SHA-256 digests
// aligned 1:1 with Easytier-MyGo/third_party/easytier.json.
var pinnedAssets = map[string]Asset{
	"darwin-amd64": {
		Tag:    PinnedTag,
		GOOS:   "darwin",
		GOARCH: "amd64",
		Name:   "easytier-macos-x86_64-v2.7.2.zip",
		URL:    "https://github.com/EasyTier/EasyTier/releases/download/v2.7.2/easytier-macos-x86_64-v2.7.2.zip",
		SHA256: "e9b7faff2c159d5a50d4a14c276f9115931d368df1950e717bca9895276f4797",
		Size:   43180991,
	},
	"darwin-arm64": {
		Tag:    PinnedTag,
		GOOS:   "darwin",
		GOARCH: "arm64",
		Name:   "easytier-macos-aarch64-v2.7.2.zip",
		URL:    "https://github.com/EasyTier/EasyTier/releases/download/v2.7.2/easytier-macos-aarch64-v2.7.2.zip",
		SHA256: "03f862277038030a58b875c2d091a3933727669bc1ad1ec77dda90bd15ccf9ab",
		Size:   39071391,
	},
	"linux-amd64": {
		Tag:    PinnedTag,
		GOOS:   "linux",
		GOARCH: "amd64",
		Name:   "easytier-linux-x86_64-v2.7.2.zip",
		URL:    "https://github.com/EasyTier/EasyTier/releases/download/v2.7.2/easytier-linux-x86_64-v2.7.2.zip",
		SHA256: "5778924eea15fc83f5019cbc26f578bb7d20e9e597c9306244d3561304b1329f",
		Size:   32181435,
	},
	"linux-arm64": {
		Tag:    PinnedTag,
		GOOS:   "linux",
		GOARCH: "arm64",
		Name:   "easytier-linux-aarch64-v2.7.2.zip",
		URL:    "https://github.com/EasyTier/EasyTier/releases/download/v2.7.2/easytier-linux-aarch64-v2.7.2.zip",
		SHA256: "61e122eb92a778f8128629ebf4e606ba9f16adf1ca734e0b8a120cef0cd22234",
		Size:   26380391,
	},
	"windows-amd64": {
		Tag:    PinnedTag,
		GOOS:   "windows",
		GOARCH: "amd64",
		Name:   "easytier-windows-x86_64-v2.7.2.zip",
		URL:    "https://github.com/EasyTier/EasyTier/releases/download/v2.7.2/easytier-windows-x86_64-v2.7.2.zip",
		SHA256: "db80fa6721df18cd2a11df9a9ee5061fc39d6ce2ffca005f213eb2b5d9c8bc95",
		Size:   42236689,
	},
	"windows-arm64": {
		Tag:    PinnedTag,
		GOOS:   "windows",
		GOARCH: "arm64",
		Name:   "easytier-windows-arm64-v2.7.2.zip",
		URL:    "https://github.com/EasyTier/EasyTier/releases/download/v2.7.2/easytier-windows-arm64-v2.7.2.zip",
		SHA256: "f6e7ccc25da79bcf8ee187625016cd0683795f06ee29c47231cc40a4e1ef6370",
		Size:   39429424,
	},
}

// SharedDir returns the shared per-user MyGo cores directory where sibling MyGo
// desktop apps cache verified EasyTier core binaries without duplicating downloads.
func SharedDir() (string, error) {
	switch runtime.GOOS {
	case "windows":
		if base := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); base != "" {
			return filepath.Join(base, "MyGo", CoresSubdir), nil
		}
		dir, err := os.UserCacheDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(dir, "MyGo", CoresSubdir), nil
	case "darwin":
		dir, err := os.UserConfigDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(dir, "MyGo", CoresSubdir), nil
	default:
		if xdg := strings.TrimSpace(os.Getenv("XDG_DATA_HOME")); xdg != "" {
			return filepath.Join(xdg, "mygo", CoresSubdir), nil
		}
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(home, ".local", "share", "mygo", CoresSubdir), nil
	}
}

// AssetName formats the official EasyTier release zip name for goos/goarch/tag,
// or returns "" if unsupported.
func AssetName(goos, goarch, tag string) string {
	osName := map[string]string{"windows": "windows", "darwin": "macos", "linux": "linux"}[goos]
	arch := map[string]string{"amd64": "x86_64", "arm64": "aarch64"}[goarch]
	if goos == "windows" && goarch == "arm64" {
		arch = "arm64"
	}
	if osName == "" || arch == "" || !supportedTagRe.MatchString(tag) {
		return ""
	}
	return fmt.Sprintf("easytier-%s-%s-%s.zip", osName, arch, tag)
}

// PinnedAsset looks up the pinned official EasyTier v2.7.2 asset for goos/goarch.
func PinnedAsset(goos, goarch string) (Asset, bool) {
	a, ok := pinnedAssets[goos+"-"+goarch]
	return a, ok
}

// AllPinnedAssets returns all pinned official EasyTier v2.7.2 assets sorted by target key.
func AllPinnedAssets() []Asset {
	keys := make([]string, 0, len(pinnedAssets))
	for k := range pinnedAssets {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	out := make([]Asset, 0, len(keys))
	for _, k := range keys {
		out = append(out, pinnedAssets[k])
	}
	return out
}

// Installed lists one host-compatible installation per tag, sorted by tag.
func Installed(baseDir string) []InstalledCore {
	entries, err := os.ReadDir(baseDir)
	if err != nil {
		return nil
	}
	var out []InstalledCore
	seen := make(map[string]bool)
	for _, e := range entries {
		tag := strings.TrimPrefix(e.Name(), cachePrefix)
		if !e.IsDir() || !supportedTagRe.MatchString(tag) || seen[tag] {
			continue
		}
		seen[tag] = true
		if core, ok := FindInstalled(baseDir, tag); ok {
			out = append(out, core)
		}
	}
	slices.SortFunc(out, func(a, b InstalledCore) int {
		return strings.Compare(a.Tag, b.Tag)
	})
	return out
}

// FindInstalled returns a host-compatible installation. Use EnsureInstalled
// to require a specific archive digest or cross-platform target.
func FindInstalled(baseDir, tag string) (InstalledCore, bool) {
	if !supportedTagRe.MatchString(tag) || !fsutil.SafePathComponent(tag) {
		return InstalledCore{}, false
	}
	return findAsset(context.Background(), baseDir, Asset{Tag: tag, GOOS: runtime.GOOS, GOARCH: runtime.GOARCH})
}

// EnsureInstalled returns an already-installed verified core for asset.Tag, or
// downloads, verifies, and atomically installs asset on demand when absent.
// Side effects: performs an HTTPS download and filesystem install only when missing.
func EnsureInstalled(ctx context.Context, opts Options, asset Asset) (InstalledCore, error) {
	return Install(ctx, opts, asset)
}

// Install reuses matching content or publishes a verified immutable generation.
// Call AcquireInstalled instead when Remove must be blocked during execution.
func Install(ctx context.Context, opts Options, asset Asset) (InstalledCore, error) {
	c, release, err := AcquireInstalled(ctx, opts, asset)
	if err == nil {
		release()
	}
	return c, err
}

// Remove deletes all targets and generations of tag unless a lease or install is active.
func Remove(baseDir, tag string) error {
	if !supportedTagRe.MatchString(tag) || !fsutil.SafePathComponent(tag) {
		return ErrInvalidAsset
	}
	resolved, err := resolveBaseDir(baseDir)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(resolved); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err := checkDir(resolved); err != nil {
		return err
	}
	release, err := cacheLock(context.Background(), tagLock(resolved, tag), true, false)
	if err != nil {
		return err
	}
	defer release()
	for _, name := range []string{tag, cachePrefix + tag} {
		dir := filepath.Join(resolved, name)
		if err := checkDir(dir); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return err
		}
		if err := os.RemoveAll(dir); err != nil {
			return err
		}
	}
	return nil
}

// resolveBaseDir returns baseDir when set or falls back to SharedDir.
func resolveBaseDir(baseDir string) (string, error) {
	if s := strings.TrimSpace(baseDir); s != "" {
		return filepath.Clean(s), nil
	}
	return SharedDir()
}

// validateAsset checks target path components, manifest bounds and archive metadata.
func validateAsset(a Asset) bool {
	if !targetPartRe.MatchString(a.GOOS) || !targetPartRe.MatchString(a.GOARCH) || a.Size < 0 || a.Size > MaxAssetBytes || len(a.Name) > 4096 || !utf8.ValidString(a.Name) {
		return false
	}
	if !supportedTagRe.MatchString(a.Tag) || !fsutil.SafePathComponent(a.Tag) {
		return false
	}
	if strings.TrimSpace(a.URL) == "" || len(a.SHA256) != 64 {
		return false
	}
	_, err := hex.DecodeString(a.SHA256)
	return err == nil
}

// binaryName appends ".exe" for Windows targets.
func binaryName(base, goos string) string {
	if goos == "windows" {
		return base + ".exe"
	}
	return base
}

// wantedEntry reports whether a zip file basename belongs to the unpacked core runtime.
func wantedEntry(base string) bool {
	if !fsutil.SafePathComponent(base) {
		return false
	}
	trimmed := strings.TrimSuffix(base, ".exe")
	if trimmed == "easytier-core" || trimmed == "easytier-cli" {
		return true
	}
	return strings.HasSuffix(base, ".dll") || strings.HasSuffix(base, ".dylib") || strings.HasSuffix(base, ".so")
}

// unpackArchive safely unpacks easytier-core, easytier-cli, and required libraries
// into an unpublished directory, recording both executable hashes as they are written.
func unpackArchive(ctx context.Context, data io.ReaderAt, size int64, dir string, m *installManifest) error {
	zr, err := zip.NewReader(data, size)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	wantCore := binaryName("easytier-core", m.GOOS)
	wantCLI := binaryName("easytier-cli", m.GOOS)

	for _, f := range zr.File {
		if err := ctx.Err(); err != nil {
			return err
		}
		if f.FileInfo().IsDir() {
			continue
		}
		cleanSlash := strings.ReplaceAll(f.Name, `\`, "/")
		if !f.Mode().IsRegular() || path.IsAbs(cleanSlash) || strings.Contains("/"+cleanSlash+"/", "/../") || strings.Contains(cleanSlash, ":") {
			return fmt.Errorf("etcores: unsafe archive path %q", f.Name)
		}
		base := path.Base(cleanSlash)
		if !wantedEntry(base) {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		digest, readErr := extractFile(ctx, root, base, rc)
		_ = rc.Close()
		if readErr != nil {
			return readErr
		}
		if base == wantCore {
			m.CoreSHA256 = digest
		}
		if base == wantCLI {
			m.CLISHA256 = digest
		}
	}
	if m.CoreSHA256 == "" || m.CLISHA256 == "" {
		return ErrMissingBinaries
	}
	return nil
}

// extractFile rejects duplicate entries and reports write, sync and close failures.
func extractFile(ctx context.Context, root *os.Root, name string, r io.Reader) (string, error) {
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0700)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(contextReader{ctx, r}, MaxAssetBytes+1))
	if err == nil && (n == 0 || n > MaxAssetBytes) {
		err = errors.New("etcores: invalid archive entry size")
	}
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	return hex.EncodeToString(h.Sum(nil)), err
}

// downloadArchive streams the bounded response into dst and checks the archive digest.
func downloadArchive(ctx context.Context, client *http.Client, a Asset, dst io.Writer, onProgress func(Progress)) (int64, error) {
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Minute}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.URL, nil)
	if err != nil {
		return 0, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("etcores: download returned HTTP %s", resp.Status)
	}
	total := resp.ContentLength
	if total <= 0 {
		total = a.Size
	}

	if total > MaxAssetBytes {
		return 0, errors.New("etcores: downloaded archive exceeds maximum size")
	}
	h := sha256.New()
	out := io.MultiWriter(dst, h)
	tmp := make([]byte, 32*1024)
	var downloaded int64
	for {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		n, rerr := resp.Body.Read(tmp)
		if n > 0 {
			downloaded += int64(n)
			if downloaded > MaxAssetBytes {
				return 0, errors.New("etcores: downloaded archive exceeds maximum size")
			}
			if _, err := out.Write(tmp[:n]); err != nil {
				return 0, err
			}
			if onProgress != nil {
				onProgress(Progress{Downloaded: downloaded, Total: total})
			}
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			return 0, rerr
		}
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if (a.Size > 0 && downloaded != a.Size) || !strings.EqualFold(hex.EncodeToString(h.Sum(nil)), a.SHA256) {
		return 0, ErrChecksumMismatch
	}
	return downloaded, nil
}

// isRegularNoSymlink reports whether p exists as a non-symlink regular file.
func isRegularNoSymlink(p string) bool {
	if link, err := fsutil.IsReparseOrSymlink(p); err != nil || link {
		return false
	}
	fi, err := os.Lstat(p)
	return err == nil && fi.Mode().IsRegular()
}
