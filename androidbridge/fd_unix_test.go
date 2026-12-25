//go:build !windows

package androidbridge

import (
	"syscall"
	"testing"
)

func TestConnFromFDSocketpair(t *testing.T) {
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatalf("Socketpair: %v", err)
	}
	c1, err := ConnFromFD(fds[0], "pair-a")
	if err != nil {
		_ = syscall.Close(fds[1])
		t.Fatalf("ConnFromFD(fds[0]): %v", err)
	}
	defer c1.Close()
	c2, err := ConnFromFD(fds[1], "pair-b")
	if err != nil {
		t.Fatalf("ConnFromFD(fds[1]): %v", err)
	}
	defer c2.Close()

	if _, err := c1.Write([]byte("ping")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	buf := make([]byte, 8)
	n, err := c2.Read(buf)
	if err != nil || string(buf[:n]) != "ping" {
		t.Fatalf("Read got %q (err=%v)", string(buf[:n]), err)
	}
}
