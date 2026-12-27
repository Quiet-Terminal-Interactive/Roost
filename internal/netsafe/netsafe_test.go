package netsafe

import (
	"errors"
	"net/http/httptest"
	"net/netip"
	"testing"
)

func TestPublic(t *testing.T) {
	for ip, want := range map[string]bool{"8.8.8.8": true, "2606:4700::1111": true, "127.0.0.1": false, "10.1.2.3": false, "169.254.169.254": false, "100.64.0.1": false, "::1": false, "::ffff:127.0.0.1": false, "fd00::1": false, "0.0.0.0": false, "64:ff9b::7f00:1": false} {
		if got := Public(netip.MustParseAddr(ip)); got != want {
			t.Errorf("Public(%s) = %v", ip, got)
		}
	}
}

func TestClientBlocksLoopback(t *testing.T) {
	s := httptest.NewServer(nil)
	defer s.Close()
	if _, err := Client(false).Get(s.URL); !errors.Is(err, ErrBlocked) {
		t.Errorf("got %v", err)
	}
	if r, err := Client(true).Get(s.URL); err != nil {
		t.Error(err)
	} else {
		r.Body.Close()
	}
}
