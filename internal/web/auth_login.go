package web

import (
	"errors"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"
)

// ErrLoginBusy is returned when password verification capacity is saturated.
var ErrLoginBusy = errors.New("web: login busy")

const (
	maxLoginBodyBytes = 64 << 10
	maxFormBodyBytes  = 1 << 20

	// At most this many login attempts run at once, bounding Argon2id memory.
	loginSemaphoreSize = 4
	// At most this many password verifications run at once in DBAuthService.
	argonSemaphoreSize = 4

	loginMaxFailuresPerEmail = 10
	loginMaxFailuresPerIP    = 100
	loginWindow              = time.Minute
)

// loginLimiter tracks failed logins per email and per client IP in a
// fixed window. The client IP comes from the last valid X-Forwarded-For
// entry only when the immediate peer is a private or loopback proxy.
type loginLimiter struct {
	mu          sync.Mutex
	byEmail     map[string]*loginBucket
	byIP        map[string]*loginBucket
	maxPerEmail int
	maxPerIP    int
	window      time.Duration
	now         func() time.Time
	purgeAt     int
}

type loginBucket struct {
	count       int
	windowStart time.Time
}

func newLoginLimiter() *loginLimiter {
	return &loginLimiter{
		byEmail:     map[string]*loginBucket{},
		byIP:        map[string]*loginBucket{},
		maxPerEmail: loginMaxFailuresPerEmail,
		maxPerIP:    loginMaxFailuresPerIP,
		window:      loginWindow,
		now:         time.Now,
		purgeAt:     4096,
	}
}

func (l *loginLimiter) bucket(m map[string]*loginBucket, key string, now time.Time) *loginBucket {
	b, ok := m[key]
	if !ok || now.Sub(b.windowStart) >= l.window {
		b = &loginBucket{windowStart: now}
		m[key] = b
	}
	return b
}

func (l *loginLimiter) purgeLocked(now time.Time) {
	if len(l.byEmail)+len(l.byIP) < l.purgeAt {
		return
	}
	for key, b := range l.byEmail {
		if now.Sub(b.windowStart) >= l.window {
			delete(l.byEmail, key)
		}
	}
	for key, b := range l.byIP {
		if now.Sub(b.windowStart) >= l.window {
			delete(l.byIP, key)
		}
	}
}

// allow reports whether another attempt is permitted right now.
func (l *loginLimiter) allow(ip, email string) bool {
	if l == nil {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	l.purgeLocked(now)
	if b := l.bucket(l.byEmail, emailKey(email), now); b.count >= l.maxPerEmail {
		return false
	}
	if b := l.bucket(l.byIP, ip, now); b.count >= l.maxPerIP {
		return false
	}
	return true
}

func (l *loginLimiter) recordFailure(ip, email string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	l.bucket(l.byEmail, emailKey(email), now).count++
	l.bucket(l.byIP, ip, now).count++
}

func (l *loginLimiter) recordSuccess(email string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.byEmail, emailKey(email))
}

func emailKey(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

func isProxyPeer(host string) bool {
	addr, err := netip.ParseAddr(strings.TrimSpace(host))
	if err != nil {
		return false
	}
	addr = addr.Unmap()
	return addr.IsPrivate() || addr.IsLoopback()
}

// clientIP keys per-IP limiting on the last valid X-Forwarded-For hop when
// the immediate peer is a private or loopback proxy. Public peers are never
// allowed to spoof via X-Forwarded-For.
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil || host == "" {
		host = strings.TrimSpace(r.RemoteAddr)
	}
	if !isProxyPeer(host) {
		return host
	}
	headers := r.Header.Values("X-Forwarded-For")
	for h := len(headers) - 1; h >= 0; h-- {
		parts := strings.Split(headers[h], ",")
		for i := len(parts) - 1; i >= 0; i-- {
			addr, err := netip.ParseAddr(strings.TrimSpace(parts[i]))
			if err == nil {
				return addr.Unmap().String()
			}
		}
	}
	return host
}

// limitBody wraps POST form handlers with a bounded request body.
func limitFormBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil && isStateChanging(r.Method) {
			r.Body = http.MaxBytesReader(w, r.Body, maxFormBodyBytes)
		}
		next.ServeHTTP(w, r)
	})
}

// tryAcquireLoginSlot takes a login concurrency slot without blocking.
func (s *Server) tryAcquireLoginSlot() bool {
	if s == nil || s.loginSem == nil {
		return true
	}
	select {
	case s.loginSem <- struct{}{}:
		return true
	default:
		return false
	}
}

func (s *Server) releaseLoginSlot() {
	if s == nil || s.loginSem == nil {
		return
	}
	select {
	case <-s.loginSem:
	default:
	}
}
