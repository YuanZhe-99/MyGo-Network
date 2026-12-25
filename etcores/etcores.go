// Package etcores provides Kyokai-style on-demand downloading, SHA-256
// verification, and atomic shared per-user installation of official EasyTier
// core binaries (easytier-core and easytier-cli).
//
// Notes: Nothing is ever downloaded automatically on import or startup; callers
// must explicitly invoke EnsureInstalled or Install on demand.
package etcores

import (
	"archive/zip"
	"bytes"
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

	"github.com/YuanZhe-99/MyGo-Helper/fsutil"
)

const (
	// PinnedTag is the verified official EasyTier release tag pinned by MyGo-Network.
	PinnedTag = "v2.7.2"
	// CoresSubdir is the directory name holding versioned EasyTier core folders.
	CoresSubdir = "cores"
	// MaxAssetBytes bounds the maximum archive size downloaded into memory (200 MiB).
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

// Installed lists all verified EasyTier cores present under baseDir sorted by tag.
func Installed(baseDir string) []InstalledCore {
	entries, err := os.ReadDir(baseDir)
	if err != nil {
		return nil
	}
	var out []InstalledCore
	for _, e := range entries {
		if !e.IsDir() || !supportedTagRe.MatchString(e.Name()) {
			continue
		}
		if core, ok := FindInstalled(baseDir, e.Name()); ok {
			out = append(out, core)
		}
	}
	slices.SortFunc(out, func(a, b InstalledCore) int {
		return strings.Compare(a.Tag, b.Tag)
	})
	return out
}

// FindInstalled checks whether tag is unpacked with both easytier-core and
// easytier-cli regular files inside baseDir.
func FindInstalled(baseDir, tag string) (InstalledCore, bool) {
	if !supportedTagRe.MatchString(tag) || !fsutil.SafePathComponent(tag) {
		return InstalledCore{}, false
	}
	dir := filepath.Join(baseDir, tag)
	coreBin := filepath.Join(dir, binaryName("easytier-core", runtime.GOOS))
	cliBin := filepath.Join(dir, binaryName("easytier-cli", runtime.GOOS))
	if !isRegularNoSymlink(coreBin) || !isRegularNoSymlink(cliBin) {
		return InstalledCore{}, false
	}
	return InstalledCore{
		Tag:        tag,
		Dir:        dir,
		CoreBinary: coreBin,
		CLIBinary:  cliBin,
	}, true
}

// EnsureInstalled returns an already-installed verified core for asset.Tag, or
// downloads, verifies, and atomically installs asset on demand when absent.
// Side effects: performs an HTTPS download and filesystem install only when missing.
func EnsureInstalled(ctx context.Context, opts Options, asset Asset) (InstalledCore, error) {
	baseDir, err := resolveBaseDir(opts.BaseDir)
	if err != nil {
		return InstalledCore{}, err
	}
	if core, ok := FindInstalled(baseDir, asset.Tag); ok {
		return core, nil
	}
	opts.BaseDir = baseDir
	return Install(ctx, opts, asset)
}

// Install explicitly downloads asset, checks its SHA-256 digest before unpacking,
// and atomically installs easytier-core, easytier-cli, and shared libraries into
// baseDir/<asset.Tag>.
// Returns: InstalledCore metadata, or ErrInvalidAsset / ErrChecksumMismatch / ErrMissingBinaries.
// Side effects: downloads asset over HTTP(S) and writes into baseDir atomically;
// nothing is left behind on verification failure.
func Install(ctx context.Context, opts Options, asset Asset) (InstalledCore, error) {
	if !validateAsset(asset) {
		return InstalledCore{}, ErrInvalidAsset
	}
	baseDir, err := resolveBaseDir(opts.BaseDir)
	if err != nil {
		return InstalledCore{}, err
	}
	if link, err := fsutil.IsReparseOrSymlink(baseDir); err != nil {
		return InstalledCore{}, err
	} else if link {
		return InstalledCore{}, fsutil.ErrSymlink
	}

	data, err := downloadArchive(ctx, opts.HTTPClient, asset.URL, asset.Size, opts.OnProgress)
	if err != nil {
		return InstalledCore{}, err
	}
	sum := sha256.Sum256(data)
	if !strings.EqualFold(hex.EncodeToString(sum[:]), asset.SHA256) {
		return InstalledCore{}, ErrChecksumMismatch
	}

	if err := os.MkdirAll(baseDir, 0o700); err != nil {
		return InstalledCore{}, err
	}
	tmpDir, err := os.MkdirTemp(baseDir, ".install-*")
	if err != nil {
		return InstalledCore{}, err
	}
	defer os.RemoveAll(tmpDir)

	targetOS := asset.GOOS
	if targetOS == "" {
		targetOS = runtime.GOOS
	}
	if err := unpackArchive(data, tmpDir, targetOS); err != nil {
		return InstalledCore{}, err
	}
	manifest := installManifest{
		Tag:         asset.Tag,
		AssetName:   asset.Name,
		SHA256:      strings.ToLower(asset.SHA256),
		InstalledAt: time.Now().UTC().Unix(),
	}
	if err := fsutil.WriteJSON(filepath.Join(tmpDir, "manifest.json"), manifest); err != nil {
		return InstalledCore{}, err
	}

	dst := filepath.Join(baseDir, asset.Tag)
	if link, err := fsutil.IsReparseOrSymlink(dst); err != nil {
		return InstalledCore{}, err
	} else if link {
		return InstalledCore{}, fsutil.ErrSymlink
	}
	if err := os.RemoveAll(dst); err != nil {
		return InstalledCore{}, err
	}
	if err := os.Rename(tmpDir, dst); err != nil {
		return InstalledCore{}, err
	}
	return InstalledCore{
		Tag:        asset.Tag,
		Dir:        dst,
		CoreBinary: filepath.Join(dst, binaryName("easytier-core", targetOS)),
		CLIBinary:  filepath.Join(dst, binaryName("easytier-cli", targetOS)),
	}, nil
}

// Remove deletes an installed EasyTier core tag directory inside baseDir.
func Remove(baseDir, tag string) error {
	if !supportedTagRe.MatchString(tag) || !fsutil.SafePathComponent(tag) {
		return ErrInvalidAsset
	}
	resolved, err := resolveBaseDir(baseDir)
	if err != nil {
		return err
	}
	return os.RemoveAll(filepath.Join(resolved, tag))
}

// resolveBaseDir returns baseDir when set or falls back to SharedDir.
func resolveBaseDir(baseDir string) (string, error) {
	if s := strings.TrimSpace(baseDir); s != "" {
		return filepath.Clean(s), nil
	}
	return SharedDir()
}

// validateAsset ensures tag, URL, and 64-hex SHA-256 digest are well-formed.
func validateAsset(a Asset) bool {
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
// into dir using fsutil.WriteFileAtomic while rejecting symlinks and path traversal.
func unpackArchive(data []byte, dir, targetOS string) error {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return err
	}
	wantCore := binaryName("easytier-core", targetOS)
	wantCLI := binaryName("easytier-cli", targetOS)
	hasCore := false
	hasCLI := false

	for _, f := range zr.File {
		if f.FileInfo().IsDir() || f.Mode()&os.ModeSymlink != 0 {
			continue
		}
		cleanSlash := path.Clean(strings.ReplaceAll(f.Name, `\`, "/"))
		if strings.HasPrefix(cleanSlash, "../") || cleanSlash == ".." {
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
		body, readErr := io.ReadAll(io.LimitReader(rc, MaxAssetBytes+1))
		_ = rc.Close()
		if readErr != nil {
			return readErr
		}
		if len(body) > MaxAssetBytes {
			return errors.New("etcores: archive entry exceeds size limit")
		}
		if err := fsutil.WriteFileAtomic(filepath.Join(dir, base), body, 0o700); err != nil {
			return err
		}
		if base == wantCore {
			hasCore = true
		}
		if base == wantCLI {
			hasCLI = true
		}
	}
	if !hasCore || !hasCLI {
		return ErrMissingBinaries
	}
	return nil
}

// downloadArchive fetches url up to MaxAssetBytes, reporting optional byte progress.
func downloadArchive(ctx context.Context, client *http.Client, url string, expectedSize int64, onProgress func(Progress)) ([]byte, error) {
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Minute}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("etcores: download returned HTTP %s", resp.Status)
	}
	total := resp.ContentLength
	if total <= 0 {
		total = expectedSize
	}

	var buf bytes.Buffer
	if total > 0 && total <= MaxAssetBytes {
		buf.Grow(int(total))
	}
	tmp := make([]byte, 32*1024)
	var downloaded int64
	for {
		n, rerr := resp.Body.Read(tmp)
		if n > 0 {
			downloaded += int64(n)
			if downloaded > MaxAssetBytes {
				return nil, errors.New("etcores: downloaded archive exceeds maximum size")
			}
			buf.Write(tmp[:n])
			if onProgress != nil {
				onProgress(Progress{Downloaded: downloaded, Total: total})
			}
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			return nil, rerr
		}
	}
	return buf.Bytes(), nil
}

// isRegularNoSymlink reports whether p exists as a non-symlink regular file.
func isRegularNoSymlink(p string) bool {
	if link, err := fsutil.IsReparseOrSymlink(p); err != nil || link {
		return false
	}
	fi, err := os.Lstat(p)
	return err == nil && fi.Mode().IsRegular()
}
