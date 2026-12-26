package netaddr

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/YuanZhe-99/MyGo-Network/etcores"
)

// detectLocalMDNSHostname derives the candidate <host>.local label on desktop OSes.
func detectLocalMDNSHostname(ctx context.Context) string {
	if runtime.GOOS == "android" || runtime.GOOS == "ios" {
		return ""
	}
	var host string
	if runtime.GOOS == "darwin" {
		cctx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
		cmd := exec.CommandContext(cctx, "/usr/sbin/scutil", "--get", "LocalHostName")
		if out, err := cmd.Output(); err == nil {
			host = strings.TrimSpace(string(out))
		}
		cancel()
	}
	if host == "" {
		if h, err := os.Hostname(); err == nil {
			host = strings.TrimSpace(h)
		}
	}
	if dot := strings.IndexByte(host, '.'); dot > 0 {
		host = host[:dot]
	}
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "" || host == "localhost" || len(host) > 63 {
		return ""
	}
	for _, r := range host {
		if !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-') {
			return ""
		}
	}
	return host + ".local"
}

// probeTailscaleCLI reads Tailscale self DNSName and IPv4s when Quad100 PTR fails.
func probeTailscaleCLI(ctx context.Context) (string, []string) {
	if runtime.GOOS == "android" || runtime.GOOS == "ios" {
		return "", nil
	}
	extra := []string{
		"/Applications/Tailscale.app/Contents/MacOS/Tailscale",
		"/usr/local/bin/tailscale",
		"/opt/homebrew/bin/tailscale",
		`C:\Program Files\Tailscale\tailscale.exe`,
		`C:\Program Files (x86)\Tailscale\tailscale.exe`,
	}
	if localAppData := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); localAppData != "" {
		extra = append(extra, filepath.Join(localAppData, "Tailscale", "tailscale.exe"))
	}
	bin := findOptionalBinary("tailscale", extra)
	if bin == "" {
		return "", nil
	}
	cctx, cancel := context.WithTimeout(ctx, 550*time.Millisecond)
	defer cancel()
	cmd := exec.CommandContext(cctx, bin, "status", "--json")
	hideCmdWindow(cmd)
	out, err := cmd.Output()
	if err != nil || len(out) == 0 {
		return "", nil
	}
	var status struct {
		Self struct {
			DNSName      string   `json:"DNSName"`
			TailscaleIPs []string `json:"TailscaleIPs"`
		} `json:"Self"`
	}
	if json.Unmarshal(out, &status) != nil {
		return "", nil
	}
	var ips []string
	for _, raw := range status.Self.TailscaleIPs {
		if ip := net.ParseIP(strings.TrimSpace(raw)); ip != nil {
			if v4 := ip.To4(); v4 != nil && !IsInvalidProxyOrReservedIP(v4) {
				ips = append(ips, v4.String())
			}
		}
	}
	return cleanHostDomain(status.Self.DNSName), ips
}

// probeEasyTierCLI reads EasyTier self hostname and IPv4 when MagicDNS PTR fails.
func probeEasyTierCLI(ctx context.Context) (string, []string) {
	if runtime.GOOS == "android" || runtime.GOOS == "ios" || ctx.Err() != nil {
		return "", nil
	}
	extra := []string{
		"/usr/local/bin/easytier-cli",
		"/opt/homebrew/bin/easytier-cli",
	}
	if localAppData := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); localAppData != "" {
		extra = append(extra, filepath.Join(localAppData, "easytier", "easytier-cli.exe"))
	}
	bin := findOptionalBinary("easytier-cli", extra)
	return probeEasyTierNode(ctx, bin, func(job context.Context, path string) ([]byte, error) {
		cmd := exec.CommandContext(job, path, "-o", "json", "node")
		hideCmdWindow(cmd)
		return cmd.Output()
	}, func(job context.Context) (string, func(), bool) {
		return etcores.AcquireCachedCLI(job, "", etcores.PinnedTag)
	})
}

// probeEasyTierNode tries the external tool first, then leases a verified local copy.
// Both attempts share the caller's deadline. The second budget includes lease acquisition.
func probeEasyTierNode(ctx context.Context, external string, run func(context.Context, string) ([]byte, error), acquire func(context.Context) (string, func(), bool)) (string, []string) {
	const attempt = 550 * time.Millisecond
	read := func(job context.Context, path string) (string, []string) {
		if job.Err() != nil || path == "" {
			return "", nil
		}
		out, err := run(job, path)
		if err != nil || job.Err() != nil {
			return "", nil
		}
		return parseEasyTierNode(out)
	}
	if external != "" {
		job, cancel := context.WithTimeout(ctx, attempt)
		domain, ips := read(job, external)
		cancel()
		if domain != "" || len(ips) != 0 {
			return domain, ips
		}
	}
	if ctx.Err() != nil {
		return "", nil
	}
	job, cancel := context.WithTimeout(ctx, attempt)
	defer cancel()
	path, release, ok := acquire(job)
	if !ok {
		return "", nil
	}
	defer release()
	if path == external {
		return "", nil
	}
	return read(job, path)
}

// parseEasyTierNode accepts a usable node name or a usable IPv4 address independently.
func parseEasyTierNode(out []byte) (string, []string) {
	var raw map[string]any
	if json.Unmarshal(out, &raw) != nil {
		return "", nil
	}
	var ips []string
	if v, ok := raw["ipv4_addr"].(string); ok {
		ipPart := strings.TrimSpace(v)
		ip := net.ParseIP(ipPart)
		if strings.Contains(ipPart, "/") {
			ip, _, _ = net.ParseCIDR(ipPart)
		}
		if v4 := ip.To4(); v4 != nil && !v4.IsLoopback() && !IsInvalidProxyOrReservedIP(v4) {
			ips = append(ips, v4.String())
		}
	}
	host := ""
	if h, ok := raw["hostname"].(string); ok {
		host = sanitizeEasyTierHostname(h)
	}
	if host == "" || len(host) > 63 {
		return "", ips
	}
	zone := "et.net"
	if z, ok := raw["tld_dns_zone"].(string); ok && strings.TrimSpace(z) != "" {
		zone = strings.TrimPrefix(strings.TrimSuffix(strings.TrimSpace(z), "."), ".")
		for label := range strings.SplitSeq(zone, ".") {
			if len(label) == 0 || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
				return "", ips
			}
		}
	}
	domain := cleanHostDomain(host + "." + zone)
	if isBareScopedMyGoZone(domain) {
		return "", ips
	}
	return domain, ips
}

// sanitizeEasyTierHostname cleans an EasyTier node hostname into a DNS label.
func sanitizeEasyTierHostname(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
			b.WriteRune(r)
		} else if r == '_' || r == ' ' {
			b.WriteByte('-')
		}
	}
	return strings.Trim(b.String(), "-")
}

// findOptionalBinary resolves an optional CLI tool from PATH or well-known system locations.
func findOptionalBinary(name string, extraPaths []string) string {
	if p, err := exec.LookPath(name); err == nil && p != "" {
		return p
	}
	for _, cand := range extraPaths {
		if cand == "" {
			continue
		}
		if info, err := os.Stat(filepath.Clean(cand)); err == nil && !info.IsDir() {
			return filepath.Clean(cand)
		}
	}
	return ""
}
