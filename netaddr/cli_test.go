package netaddr

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// TestDiagnosticFallback checks the external result before borrowing a local executable.
func TestDiagnosticFallback(t *testing.T) {
	for _, tc := range []struct {
		name, external, output string
		failed                 bool
		want                   string
	}{
		{"missing", "", "", false, "cached.et.net"},
		{"exit", "external", `{"hostname":"partial"}`, true, "cached.et.net"},
		{"empty", "external", "", false, "cached.et.net"},
		{"malformed", "external", `{`, false, "cached.et.net"},
		{"unusable", "external", `{"hostname":"---","ipv4_addr":"invalid"}`, false, "cached.et.net"},
		{"bad prefix", "external", `{"ipv4_addr":"10.0.0.7/99"}`, false, "cached.et.net"},
		{"bad zone", "external", `{"hostname":"primary","tld_dns_zone":"bad..zone"}`, false, "cached.et.net"},
		{"loopback", "external", `{"ipv4_addr":"127.0.0.1"}`, false, "cached.et.net"},
		{"valid", "external", `{"hostname":"primary"}`, false, "primary.et.net"},
		{"address", "external", `{"ipv4_addr":"10.0.0.7/24"}`, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var events []string
			acquire := func(context.Context) (string, func(), bool) {
				events = append(events, "lease")
				return "local", func() { events = append(events, "release") }, true
			}
			run := func(_ context.Context, path string) ([]byte, error) {
				events = append(events, path)
				if path == "local" {
					return []byte(`{"hostname":"cached"}`), nil
				}
				if tc.failed {
					return []byte(tc.output), errors.New("command failed")
				}
				return []byte(tc.output), nil
			}
			domain, ips := probeEasyTierNode(t.Context(), tc.external, run, acquire)
			var want []string
			if tc.external != "" {
				want = append(want, tc.external)
			}
			if tc.want == "cached.et.net" {
				want = append(want, "lease", "local", "release")
			}
			if domain != tc.want || !slices.Equal(events, want) || (tc.want == "" && !slices.Equal(ips, []string{"10.0.0.7"})) {
				t.Fatalf("domain=%q ips=%v events=%v", domain, ips, events)
			}
		})
	}
}

// TestDiagnosticLeaseCleanup checks cancellation during acquisition and duplicate executable paths.
func TestDiagnosticLeaseCleanup(t *testing.T) {
	for _, path := range []string{"external", "local"} {
		ctx, cancel := context.WithCancel(t.Context())
		var calls, releases int
		run := func(context.Context, string) ([]byte, error) {
			calls++
			return nil, errors.New("unavailable")
		}
		acquire := func(context.Context) (string, func(), bool) {
			if path == "local" {
				cancel()
			}
			return path, func() { releases++ }, true
		}
		probeEasyTierNode(ctx, "external", run, acquire)
		cancel()
		if calls != 1 || releases != 1 {
			t.Fatalf("calls=%d releases=%d", calls, releases)
		}
	}
}

// TestDiagnosticDeadline distinguishes an attempt timeout from exhaustion of the parent budget.
func TestDiagnosticDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, budget := range []time.Duration{100 * time.Millisecond, 700 * time.Millisecond} {
			ctx, cancel := context.WithTimeout(t.Context(), budget)
			var calls, leases, releases int
			acquire := func(job context.Context) (string, func(), bool) {
				leases++
				if job.Err() != nil || ctx.Err() != nil {
					t.Fatal("lease after deadline")
				}
				return "local", func() { releases++ }, true
			}
			run := func(job context.Context, _ string) ([]byte, error) {
				calls++
				<-job.Done()
				return []byte(`{"hostname":"late"}`), nil
			}
			start := time.Now()
			domain, ips := probeEasyTierNode(ctx, "external", run, acquire)
			cancel()
			want := 1
			if budget > 550*time.Millisecond {
				want = 2
			}
			if domain != "" || len(ips) != 0 || time.Since(start) != budget || calls != want || leases != want-1 || releases != leases {
				t.Fatalf("budget=%v calls=%d leases=%d releases=%d", budget, calls, leases, releases)
			}
		}
	})
}

// TestMissingDiagnosticBackoff checks negative expiry and explicit network invalidation.
func TestMissingDiagnosticBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cliAnswers.Clear()
		defer cliAnswers.Clear()
		var attempts atomic.Int32
		probe := func(ctx context.Context) (string, []string) {
			return probeEasyTierNode(ctx, "", nil, func(context.Context) (string, func(), bool) {
				attempts.Add(1)
				return "", nil, false
			})
		}
		check := func(want int32) {
			t.Helper()
			domain, ips := cachedCLI(t.Context(), KindEasyTier, probe)
			if domain != "" || len(ips) != 0 || attempts.Load() != want {
				t.Fatalf("attempts=%d want=%d", attempts.Load(), want)
			}
		}
		check(1)
		time.Sleep(29 * time.Second)
		check(1)
		time.Sleep(time.Second)
		check(2)
		InvalidateLocalCache()
		check(3)
	})
}
