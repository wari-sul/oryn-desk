package web

import (
	"errors"
	"net"
	"net/http"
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
// fixed window. Keys are derived from the email and the TCP peer address
// only: forwarded headers are not trusted.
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

// clientIP derives the rate-limit key from the TCP peer address. It
// deliberately ignores X-Forwarded-For and similar headers, which are
// client-controlled unless a trusted proxy strips them.
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil && host != "" {
		return host
	}
	return strings.TrimSpace(r.RemoteAddr)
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
