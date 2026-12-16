package web

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/wari-sul/oryn-desk/internal/config"
)

type failingLoginAuth struct{ StubAuth }

func (failingLoginAuth) Login(context.Context, string, string) (*Principal, string, error) {
	return nil, "", ErrInvalidCredentials
}

func TestClientIPTrustedProxy(t *testing.T) {
	cases := []struct {
		name       string
		remoteAddr string
		xff        string
		want       string
	}{
		{name: "public peer ignores spoofed xff", remoteAddr: "203.0.113.10:5555", xff: "198.51.100.7", want: "203.0.113.10"},
		{name: "private peer takes last hop", remoteAddr: "10.0.0.2:5555", xff: "203.0.113.9, 198.51.100.7", want: "198.51.100.7"},
		{name: "private peer skips trailing invalid", remoteAddr: "10.0.0.2:5555", xff: "198.51.100.7, not-an-ip", want: "198.51.100.7"},
		{name: "private peer no valid falls back", remoteAddr: "10.0.0.2:5555", xff: "garbage", want: "10.0.0.2"},
		{name: "private peer no header falls back", remoteAddr: "10.0.0.2:5555", want: "10.0.0.2"},
		{name: "loopback ipv4 peer trusts xff", remoteAddr: "127.0.0.1:1234", xff: "198.51.100.20", want: "198.51.100.20"},
		{name: "loopback ipv6 peer trusts xff", remoteAddr: "[::1]:1234", xff: "2001:db8::1", want: "2001:db8::1"},
		{name: "private ipv6 ula peer trusts xff", remoteAddr: "[fd00::2]:1234", xff: "2001:db8::9", want: "2001:db8::9"},
		{name: "whitespace around entries trimmed", remoteAddr: "10.0.0.2:5555", xff: " 198.51.100.1 , 198.51.100.7 ", want: "198.51.100.7"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("POST", "/login", nil)
			req.RemoteAddr = tc.remoteAddr
			if tc.xff != "" {
				req.Header.Set("X-Forwarded-For", tc.xff)
			}
			if got := clientIP(req); got != tc.want {
				t.Fatalf("clientIP = %q, want %q", got, tc.want)
			}
		})
	}
	t.Run("multiple xff headers use rightmost", func(t *testing.T) {
		req := httptest.NewRequest("POST", "/login", nil)
		req.RemoteAddr = "10.0.0.2:5555"
		req.Header.Add("X-Forwarded-For", "198.51.100.7")
		req.Header.Add("X-Forwarded-For", "198.51.100.8")
		if got := clientIP(req); got != "198.51.100.8" {
			t.Fatalf("clientIP = %q, want 198.51.100.8", got)
		}
	})
}

func newProxyLoginServer(t *testing.T, maxPerIP, maxPerEmail int) *Server {
	t.Helper()
	srv, err := NewServer(Deps{
		Config: config.Config{MockPMSEnabled: true},
		Auth:   failingLoginAuth{},
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.loginLimiter.maxPerIP = maxPerIP
	srv.loginLimiter.maxPerEmail = maxPerEmail
	return srv
}

func loginFrom(h http.Handler, remoteAddr, xff, email string) *httptest.ResponseRecorder {
	form := url.Values{"email": {email}, "password": {"wrong"}}
	req := httptest.NewRequest("POST", "/login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.RemoteAddr = remoteAddr
	if xff != "" {
		req.Header.Set("X-Forwarded-For", xff)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestLoginLimiterSeparatesClientsBehindPrivateProxy(t *testing.T) {
	srv := newProxyLoginServer(t, 3, 100)
	h := srv.Handler()
	const proxy = "10.0.0.5:4321"

	for i := 0; i < 3; i++ {
		rec := loginFrom(h, proxy, "203.0.113.9, 198.51.100.10", fmt.Sprintf("a%d@example.com", i))
		if rec.Code != http.StatusOK {
			t.Fatalf("client A attempt %d = %d, want 200", i+1, rec.Code)
		}
	}
	rec := loginFrom(h, proxy, "203.0.113.9, 198.51.100.10", "a4@example.com")
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("client A over limit = %d, want 429", rec.Code)
	}
	rec = loginFrom(h, proxy, "203.0.113.9, 198.51.100.20", "b1@example.com")
	if rec.Code != http.StatusOK {
		t.Fatalf("client B behind same proxy = %d, want 200 (separate bucket)", rec.Code)
	}
}

func TestLoginLimiterKeepsPerEmailAcrossClients(t *testing.T) {
	srv := newProxyLoginServer(t, 100, 2)
	h := srv.Handler()
	const proxy = "10.0.0.5:4321"

	for i := 0; i < 2; i++ {
		rec := loginFrom(h, proxy, "198.51.100.10", "same@example.com")
		if rec.Code != http.StatusOK {
			t.Fatalf("attempt %d = %d, want 200", i+1, rec.Code)
		}
	}
	rec := loginFrom(h, proxy, "198.51.100.20", "same@example.com")
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("same email from second client = %d, want 429", rec.Code)
	}
}

func TestLoginLimiterIgnoresXFFFromPublicPeer(t *testing.T) {
	srv := newProxyLoginServer(t, 3, 100)
	h := srv.Handler()
	const peer = "203.0.113.50:9999"

	for i := 0; i < 3; i++ {
		rec := loginFrom(h, peer, fmt.Sprintf("198.51.100.%d", i+1), fmt.Sprintf("p%d@example.com", i))
		if rec.Code != http.StatusOK {
			t.Fatalf("attempt %d = %d, want 200", i+1, rec.Code)
		}
	}
	rec := loginFrom(h, peer, "198.51.100.99", "p4@example.com")
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("spoofed xff from public peer = %d, want 429", rec.Code)
	}
}
