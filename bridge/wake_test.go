package bridge

import (
	"context"
	"encoding/json"
	"net"
	"testing"
)

// wakeHandler records the exact network passed through scoped control messages.
type wakeHandler struct {
	*mockHandler
	scopes chan string
}

// RegisterServiceForNetwork records service scope without a global registration.
func (h *wakeHandler) RegisterServiceForNetwork(_ context.Context, _ Caller, _ string, _ ServiceRegistration, id string) error {
	h.scopes <- "service/" + id
	return nil
}

// AcquireLeaseForNetwork records lease scope without a global acquisition.
func (h *wakeHandler) AcquireLeaseForNetwork(_ context.Context, _ Caller, _ string, _ LeaseRequest, id string) error {
	h.scopes <- "lease/" + id
	return nil
}

// TestScopedWakeWire rejects scope loss even if an older handler supports global demand.
func TestScopedWakeWire(t *testing.T) {
	h := &wakeHandler{newMockHandler(), make(chan string, 4)}
	s := NewServer(h, DefaultUserPermissions())
	legacy := NewServer(h.mockHandler, DefaultUserPermissions())
	for _, tc := range []struct{ wire, want string }{
		{`{"op":"lease.acquire.scoped","wake_network_id":"a","lease":{"app_id":"fixture"}}`, "lease/a"},
		{`{"op":"service.register.scoped","wake_network_id":"b","service":{"app_id":"fixture","service":"test","port":4212}}`, "service/b"},
		{`{"op":"lease.acquire.scoped","lease":{"app_id":"fixture"}}`, ""},
		{`{"op":"service.register.scoped","wake_network_id":"bad id","service":{"app_id":"fixture","service":"test","port":4212}}`, ""},
	} {
		var req Request
		if err := json.Unmarshal([]byte(tc.wire), &req); err != nil {
			t.Fatal(err)
		}
		if legacy.dispatchControl(t.Context(), Caller{}, "fixture", req).OK {
			t.Fatal("legacy request widened")
		}
		r := s.dispatchControl(t.Context(), Caller{}, "fixture", req)
		if r.OK != (tc.want != "") {
			t.Fatalf("%s: %+v", tc.wire, r)
		}
		select {
		case got := <-h.scopes:
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		default:
			if tc.want != "" {
				t.Fatalf("missing %q", tc.want)
			}
		}
	}
	client := NewClient(func(context.Context) (net.Conn, error) {
		a, b := net.Pipe()
		go s.ServeConn(t.Context(), b, Caller{TrustedAndroid: true, AppID: "fixture"})
		return a, nil
	})
	status, err := client.Status(t.Context())
	if err != nil || !hasCapability(status, "wake.scoped") {
		t.Fatalf("scope unavailable: %v", err)
	}
	lease, err := client.AcquireLeaseForNetwork(t.Context(), LeaseRequest{AppID: "fixture"}, "a")
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	svc, err := client.RegisterServiceSessionForNetwork(t.Context(), ServiceRegistration{AppID: "fixture", Service: "test", Port: 4212}, "b")
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	if len(h.scopes) != 2 || <-h.scopes != "lease/a" || <-h.scopes != "service/b" {
		t.Fatal("lost wake scope")
	}
}
