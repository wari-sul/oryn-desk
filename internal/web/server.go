package web

import (
	"context"
	"errors"
	"html/template"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wari-sul/oryn-desk/internal/ai"
	"github.com/wari-sul/oryn-desk/internal/config"
	"github.com/wari-sul/oryn-desk/internal/events"
	"github.com/wari-sul/oryn-desk/internal/knowledge"
	"github.com/wari-sul/oryn-desk/internal/pms"
	"github.com/wari-sul/oryn-desk/internal/properties"
	syncsvc "github.com/wari-sul/oryn-desk/internal/sync"
	"github.com/wari-sul/oryn-desk/internal/workflow"
)

// Server wires the dashboard, auth stub, healthz and static assets.
// L1/L7 replace stub.go handlers and add pages without changing these routes.
type Server struct {
	cfg       config.Config
	pool      *pgxpool.Pool
	registry  *events.Registry
	auth      AuthService
	pms       pms.Registry
	knowledge knowledge.Service
	sync      syncsvc.Service
	ai        ai.Engine
	messaging workflow.MessagingService
	drafts    workflow.DraftService
	actions   workflow.ActionItemService
	autopilot workflow.AutopilotService
	audit     workflow.AuditService
	inbox     workflow.InboxService
	reply     workflow.ReplyService
	// Properties owns manual property CRUD plus reply settings and
	// archiving; Sections owns knowledge sections and markdown import;
	// TestChat backs guest simulation sign-in plus the host test card.
	props    properties.Service
	sections knowledge.SectionService
	testchat workflow.TestChatService
	tmpl     map[string]*template.Template
	handler  http.Handler

	loginLimiter *loginLimiter
	loginSem     chan struct{}
	logger       *slog.Logger
}

// Deps carries the server dependencies. Optional services default to stubs.
type Deps struct {
	Config   config.Config
	Pool     *pgxpool.Pool
	Registry *events.Registry
	Auth     AuthService

	PMS       pms.Registry
	Knowledge knowledge.Service
	Sync      syncsvc.Service
	AI        ai.Engine
	Messaging workflow.MessagingService
	Drafts    workflow.DraftService
	Actions   workflow.ActionItemService
	Autopilot workflow.AutopilotService
	Audit     workflow.AuditService
	Inbox     workflow.InboxService
	Reply     workflow.ReplyService
	Props     properties.Service
	Sections  knowledge.SectionService
	TestChat  workflow.TestChatService
	Logger    *slog.Logger
}

func NewServer(d Deps) (*Server, error) {
	tmpl, err := parseTemplates()
	if err != nil {
		return nil, err
	}
	if d.Registry == nil {
		d.Registry = events.DefaultRegistry()
	}
	if d.Auth == nil {
		d.Auth = StubAuth{}
	}
	if d.PMS == nil {
		d.PMS = pms.StubRegistry{}
	}
	if d.Knowledge == nil {
		d.Knowledge = knowledge.StubService{}
	}
	if d.Sync == nil {
		d.Sync = syncsvc.StubService{}
	}
	if d.AI == nil {
		d.AI = ai.StubEngine{}
	}
	if d.Messaging == nil {
		d.Messaging = workflow.StubMessaging{}
	}
	if d.Drafts == nil {
		d.Drafts = workflow.StubDrafts{}
	}
	if d.Actions == nil {
		d.Actions = workflow.StubActionItems{}
	}
	if d.Autopilot == nil {
		d.Autopilot = workflow.StubAutopilot{}
	}
	if d.Audit == nil {
		d.Audit = workflow.StubAudit{}
	}
	if d.Inbox == nil {
		d.Inbox = workflow.StubInbox{}
	}
	if d.Reply == nil {
		d.Reply = workflow.StubReply{}
	}
	if d.Props == nil {
		d.Props = properties.StubService{}
	}
	if d.Sections == nil {
		d.Sections = knowledge.StubService{}
	}
	if d.TestChat == nil {
		d.TestChat = workflow.StubTestChat{}
	}
	logger := d.Logger
	if logger == nil {
		logger = slog.Default()
	}
	s := &Server{
		cfg: d.Config, pool: d.Pool, registry: d.Registry, auth: d.Auth,
		pms: d.PMS, knowledge: d.Knowledge, sync: d.Sync, ai: d.AI,
		messaging: d.Messaging, drafts: d.Drafts, actions: d.Actions,
		autopilot: d.Autopilot, audit: d.Audit, inbox: d.Inbox, reply: d.Reply,
		props: d.Props, sections: d.Sections, testchat: d.TestChat, tmpl: tmpl,
		loginLimiter: newLoginLimiter(),
		loginSem:     make(chan struct{}, loginSemaphoreSize),
		logger:       logger,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.healthz)
	mux.HandleFunc("GET /{$}", s.home)
	mux.HandleFunc("GET /login", s.loginPage)
	mux.HandleFunc("POST /login", s.loginSubmit)
	mux.Handle("POST /logout", RequireAuth(RequireCSRF(http.HandlerFunc(s.logout))))
	mux.Handle("POST /switch-tenant", RequireAuth(RequireCSRF(http.HandlerFunc(s.HandleSwitchTenant))))
	mux.Handle("GET /static/", http.FileServerFS(staticFS))
	s.RegisterDashboardRoutes(mux, RequireAuth, RequireRole, RequireCSRF)
	s.registerGuestRoutes(mux)
	s.handler = securityHeadersMiddleware(s.recoverMiddleware(s.authMiddleware(mux)))
	return s, nil
}

func (s *Server) Handler() http.Handler { return s.handler }

// healthz reports ok only when the database pool answers (when configured).
func (s *Server) healthz(w http.ResponseWriter, r *http.Request) {
	if s.pool != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := s.pool.Ping(ctx); err != nil {
			writeText(w, http.StatusServiceUnavailable, "unavailable\n")
			return
		}
	}
	writeText(w, http.StatusOK, "ok\n")
}

// MetricsServer serves /metrics on the internal address only.
func (s *Server) MetricsServer(addr string) *http.Server {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", s.registry.Handler())
	mux.HandleFunc("GET /healthz", s.healthz)
	return &http.Server{
		Addr: addr, Handler: mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       time.Minute,
	}
}

func (s *Server) Serve(ctx context.Context, addr string) error {
	// WriteTimeout stays generous so sandbox eval turns can finish.
	srv := &http.Server{
		Addr: addr, Handler: s.handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      5 * time.Minute,
		IdleTimeout:       2 * time.Minute,
	}
	errCh := make(chan error, 1)
	go func() { errCh <- srv.ListenAndServe() }()
	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
		return nil
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

// Conservative CSP: vendored same-origin assets plus the inline bootstrap
// script and HTMX-driven inline styles used by the layout.
const contentSecurityPolicyHeader = "default-src 'self'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self' data:; connect-src 'self'; object-src 'none'; frame-ancestors 'none'; base-uri 'self'; form-action 'self'"

func securityHeadersMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		// Dynamic and authenticated responses must never be stored by
		// shared caches. Static assets keep normal caching behavior.
		if !strings.HasPrefix(r.URL.Path, "/static/") {
			h.Set("Cache-Control", "no-store")
		}
		h.Set("Content-Security-Policy", contentSecurityPolicyHeader)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=()")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) recoverMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				s.logPanic(r, rec)
				http.Error(w, "internal error", http.StatusInternalServerError)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// authMiddleware attaches a principal when a session cookie resolves.
// It never rejects here: L1 page handlers decide redirects; stub routes stay open.
func (s *Server) authMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c, err := r.Cookie(sessionCookie); err == nil && c.Value != "" {
			if p, err := s.auth.PrincipalForToken(r.Context(), c.Value); err == nil && p != nil {
				r = r.WithContext(WithPrincipal(r.Context(), p))
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) home(w http.ResponseWriter, r *http.Request) {
	p := PrincipalFromContext(r.Context())
	if p == nil {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	s.renderDashboard(w, r, "dashboard.html", s.dashboardData(r, p))
}

func (s *Server) loginPage(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, "login.html", pageData{Title: "Sign in"})
}

func (s *Server) loginSubmit(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxLoginBodyBytes)
	if err := r.ParseForm(); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			http.Error(w, "request too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	email := r.FormValue("email")
	ip := clientIP(r)
	if !s.loginLimiter.allow(ip, email) {
		w.Header().Set("Retry-After", "60")
		http.Error(w, "too many attempts", http.StatusTooManyRequests)
		return
	}
	if !s.tryAcquireLoginSlot() {
		w.Header().Set("Retry-After", "5")
		http.Error(w, "too many attempts", http.StatusServiceUnavailable)
		return
	}
	defer s.releaseLoginSlot()
	p, token, err := s.auth.Login(r.Context(), email, r.FormValue("password"))
	if err != nil {
		if errors.Is(err, ErrLoginBusy) {
			w.Header().Set("Retry-After", "5")
			http.Error(w, "too many attempts", http.StatusServiceUnavailable)
			return
		}
		s.loginLimiter.recordFailure(ip, email)
		s.render(w, r, "login.html", pageData{Title: "Sign in", Message: "Invalid email or password."})
		return
	}
	s.loginLimiter.recordSuccess(email)
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: token, Path: "/",
		HttpOnly: true, Secure: s.cfg.CookieSecure, SameSite: http.SameSiteLaxMode,
		MaxAge: s.sessionMaxAge(),
	})
	_ = p
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		_ = s.auth.Logout(r.Context(), c.Value)
	}
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: "", Path: "/",
		HttpOnly: true, Secure: s.cfg.CookieSecure, SameSite: http.SameSiteLaxMode,
		MaxAge: -1,
	})
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}
