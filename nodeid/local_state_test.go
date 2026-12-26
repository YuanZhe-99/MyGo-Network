package nodeid

import (
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// TestV1InstallationCompatibility freezes complete installation inputs and the original wire representation.
func TestV1InstallationCompatibility(t *testing.T) {
	for _, v := range []struct {
		platform string
		parts    []string
		want     string
	}{
		{"windows", []string{" Fixture-Install ", "AB012345"}, "51e1 5788 6e90 7f22"},
		{"darwin", []string{"FIXTURE-PLATFORM", "fixture-volume"}, "f0f0 fba6 4a51 f55d"},
		{"linux", []string{"0123456789abcdef0123456789abcdef\n"}, "111b e5b9 6425 811b"},
		{"android", []string{"fixture-android"}, "34c8 fab5 18e6 cd2f"},
	} {
		id := Derive(v.platform, v.parts...)
		saved, err := Parse(v.want)
		if err != nil || id != saved || id.Format() != v.want {
			t.Errorf("%s v1 pairing address changed", v.platform)
		}
	}
}

// TestTransientVolumeRead coalesces unavailable results and retries the complete fingerprint.
func TestTransientVolumeRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		resetLocalCache()
		defer resetLocalCache()
		calls := 0
		lookup := func(func() (NodeID, error)) (NodeID, error) {
			calls++
			if calls == 1 {
				return volumeIdentity("windows", "fixture-install", "")
			}
			return volumeIdentity("windows", "fixture-install", "ab012345")
		}
		for range 100 {
			if id, err := readLocalID(lookup); !errors.Is(err, ErrUnavailable) || !id.IsZero() {
				t.Fatal("temporary fallback escaped")
			}
		}
		if calls != 1 {
			t.Fatal("failed identity reads were repeated")
		}
		time.Sleep(time.Second)
		for range 100 {
			if id, err := readLocalID(lookup); err != nil || id.Format() != "51e1 5788 6e90 7f22" {
				t.Fatal("original identity did not recover")
			}
		}
		if calls != 2 {
			t.Fatal("successful installation identity was not retained")
		}
	})
}

// TestInstallationInputs rejects partial fingerprints rather than caching an alternate ID.
func TestInstallationInputs(t *testing.T) {
	for _, platform := range []string{"windows", "darwin"} {
		if id, err := volumeIdentity(platform, "stable", " "); err == nil || !id.IsZero() {
			t.Fatal("partial fingerprint accepted")
		}
		if id, err := volumeIdentity(platform, "stable", "volume"); err != nil || id != Derive(platform, "stable", "volume") {
			t.Fatal("v1 identity changed")
		}
	}
	for _, v := range []string{"uninitialized", "00000000000000000000000000000000", "xyz"} {
		if validMachineID(v) {
			t.Fatal("placeholder accepted")
		}
	}
	if !validMachineID("abcdef1234567890abcdef1234567890") {
		t.Fatal("valid machine id rejected")
	}
}

// TestProviderChangeDuringRead verifies that an old in-flight provider cannot win after replacement.
func TestProviderChangeDuringRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		defer RegisterAndroidProvider(nil)
		started, release := make(chan struct{}), make(chan struct{})
		var calls atomic.Int32
		RegisterAndroidProvider(func() (NodeID, error) {
			if calls.Add(1) == 1 {
				close(started)
			}
			<-release
			return NodeID{1}, nil
		})
		get := func() NodeID {
			id, _ := readLocalID(func(fn func() (NodeID, error)) (NodeID, error) { return fn() })
			return id
		}
		result := make(chan NodeID, 2)
		go func() { result <- get() }()
		<-started
		go func() { result <- get() }()
		synctest.Wait()
		RegisterAndroidProvider(func() (NodeID, error) { return NodeID{2}, nil })
		if id := get(); id != (NodeID{2}) {
			t.Fatal("new provider lost")
		}
		close(release)
		if <-result != (NodeID{2}) || <-result != (NodeID{2}) || get() != (NodeID{2}) || calls.Load() != 1 {
			t.Fatal("stale or duplicate computation")
		}
	})
}
