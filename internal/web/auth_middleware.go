package web

import (
	"crypto/subtle"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
)

// RequireAuth rejects unauthenticated requests (401 for API/HTMX, 303 for browsers).
func RequireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if PrincipalFromContext(r.Context()) == nil {
			writeUnauthenticated(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// RequireAuth is the Server-method form of RequireAuth.
func (s *Server) RequireAuth(next http.Handler) http.Handler { return RequireAuth(next) }

// RequireRole rejects principals whose role is empty or not in allowed.
func RequireRole(allowed ...string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p := PrincipalFromContext(r.Context())
			if p == nil || strings.TrimSpace(p.Role) == "" {
				writeText(w, http.StatusForbidden, "forbidden\n")
				return
			}
			for _, role := range allowed {
				if p.Role == role {
					next.ServeHTTP(w, r)
					return
				}
			}
			writeText(w, http.StatusForbidden, "forbidden\n")
		})
	}
}

// RequireRole is the Server-method form of RequireRole.
func (s *Server) RequireRole(allowed ...string) func(http.Handler) http.Handler {
	return RequireRole(allowed...)
}

// RequireCSRF guards state-changing authenticated requests.
func RequireCSRF(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isStateChanging(r.Method) {
			next.ServeHTTP(w, r)
			return
		}
		p := PrincipalFromContext(r.Context())
		if p == nil {
			next.ServeHTTP(w, r)
			return
		}
		if !validCSRFOrigin(r) || !validCSRFToken(r, p) {
			writeText(w, http.StatusForbidden, "forbidden\n")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// RequireCSRF is the Server-method form of RequireCSRF.
func (s *Server) RequireCSRF(next http.Handler) http.Handler { return RequireCSRF(next) }

// HandleSwitchTenant rotates the session into target tenant (form: tenant_id).
func (s *Server) HandleSwitchTenant(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeText(w, http.StatusMethodNotAllowed, "method not allowed\n")
		return
	}
	if s == nil || s.auth == nil {
		s.writeInternalError(w, r, "web: switch tenant", errors.New("web: auth service unavailable"))
		return
	}
	c, err := r.Cookie(sessionCookie)
	if err != nil || strings.TrimSpace(c.Value) == "" {
		writeUnauthenticated(w, r)
		return
	}
	targetRaw := strings.TrimSpace(r.FormValue("tenant_id"))
	if targetRaw == "" {
		targetRaw = strings.TrimSpace(r.FormValue("target_tenant_id"))
	}
	if targetRaw == "" {
		targetRaw = strings.TrimSpace(r.FormValue("tenantId"))
	}
	targetID, err := uuid.Parse(targetRaw)
	if err != nil {
		writeText(w, http.StatusBadRequest, "bad request\n")
		return
	}
	_, newToken, err := s.auth.SwitchTenant(r.Context(), c.Value, targetID)
	if err != nil {
		switch {
		case errors.Is(err, ErrTenantForbidden):
			writeText(w, http.StatusForbidden, "forbidden\n")
		case errors.Is(err, ErrInvalidSession):
			writeUnauthenticated(w, r)
		default:
			s.writeInternalError(w, r, "web: switch tenant", err)
		}
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: newToken, Path: "/",
		HttpOnly: true, Secure: s.cfg.CookieSecure, SameSite: http.SameSiteLaxMode,
		MaxAge: s.sessionMaxAge(),
	})
	if r.Header.Get("HX-Request") == "true" {
		w.Header().Set("HX-Redirect", "/inbox")
		w.WriteHeader(http.StatusOK)
		return
	}
	http.Redirect(w, r, "/inbox", http.StatusSeeOther)
}

func (s *Server) sessionMaxAge() int {
	if da, ok := s.auth.(*DBAuthService); ok && da != nil && da.ttl > 0 {
		return int(da.ttl / time.Second)
	}
	return 7 * 24 * 3600
}

func writeUnauthenticated(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("HX-Request") == "true" {
		w.Header().Set("HX-Redirect", "/login")
		writeText(w, http.StatusUnauthorized, "unauthorized\n")
		return
	}
	if strings.Contains(strings.ToLower(r.Header.Get("Accept")), "application/json") {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte("{\"error\":\"unauthorized\"}\n"))
		return
	}
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func isStateChanging(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	default:
		return false
	}
}

func validCSRFOrigin(r *http.Request) bool {
	if strings.EqualFold(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")), "cross-site") {
		return false
	}
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
		return sameHostURL(origin, r.Host)
	}
	if referer := strings.TrimSpace(r.Header.Get("Referer")); referer != "" {
		return sameHostURL(referer, r.Host)
	}
	return false
}

func sameHostURL(raw, host string) bool {
	if host == "" {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	return u.Host == host
}

func validCSRFToken(r *http.Request, p *Principal) bool {
	if p == nil || p.CSRFToken == "" {
		return false
	}
	candidates := []string{r.Header.Get("X-CSRF-Token")}
	// ParseForm skips multipart bodies, so file-upload forms would never
	// see their field token. Parse those explicitly within the same bound
	// the form routes use.
	if ct, _, _ := strings.Cut(r.Header.Get("Content-Type"), ";"); strings.TrimSpace(ct) == "multipart/form-data" {
		_ = r.ParseMultipartForm(maxFormBodyBytes)
	} else {
		_ = r.ParseForm()
	}
	for _, field := range []string{"csrf_token", "_csrf"} {
		candidates = append(candidates, r.Form[field]...)
		if v := r.FormValue(field); v != "" {
			candidates = append(candidates, v)
		}
	}
	for _, candidate := range candidates {
		if candidate == "" {
			continue
		}
		if subtle.ConstantTimeCompare([]byte(candidate), []byte(p.CSRFToken)) == 1 {
			return true
		}
	}
	return false
}
