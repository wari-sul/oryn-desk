package web

import (
	"context"
	"errors"
	"html/template"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wari-sul/oryn-desk/internal/ai"
	"github.com/wari-sul/oryn-desk/internal/config"
	"github.com/wari-sul/oryn-desk/internal/events"
	"github.com/wari-sul/oryn-desk/internal/knowledge"
	"github.com/wari-sul/oryn-desk/internal/pms"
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
	tmpl      map[string]*template.Template
	handler   http.Handler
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
	s := &Server{
		cfg: d.Config, pool: d.Pool, registry: d.Registry, auth: d.Auth,
		pms: d.PMS, knowledge: d.Knowledge, sync: d.Sync, ai: d.AI,
		messaging: d.Messaging, drafts: d.Drafts, actions: d.Actions,
		autopilot: d.Autopilot, audit: d.Audit, inbox: d.Inbox, tmpl: tmpl,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.healthz)
	mux.HandleFunc("GET /{$}", s.home)
	mux.HandleFunc("GET /login", s.loginPage)
	mux.HandleFunc("POST /login", s.loginSubmit)
	mux.HandleFunc("POST /logout", s.logout)
	mux.HandleFunc("GET /inbox", s.stubPage)
	mux.HandleFunc("GET /properties", s.stubPage)
	mux.HandleFunc("GET /action-items", s.stubPage)
	mux.HandleFunc("GET /settings", s.stubPage)
	mux.HandleFunc("GET /sandbox", s.stubPage)
	mux.Handle("GET /static/", http.FileServerFS(staticFS))
	mux.HandleFunc("POST /webhooks/pms/mock", s.mockWebhook)
	s.handler = s.recoverMiddleware(s.authMiddleware(mux))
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
	return &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
}

func (s *Server) Serve(ctx context.Context, addr string) error {
	srv := &http.Server{Addr: addr, Handler: s.handler, ReadHeaderTimeout: 10 * time.Second}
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

func (s *Server) recoverMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if recover() != nil {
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
	if PrincipalFromContext(r.Context()) == nil {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	s.render(w, r, "dashboard.html", pageData{Title: "Dashboard"})
}

func (s *Server) loginPage(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, "login.html", pageData{Title: "Sign in"})
}

func (s *Server) loginSubmit(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	p, token, err := s.auth.Login(r.Context(), r.FormValue("email"), r.FormValue("password"))
	if err != nil {
		s.render(w, r, "login.html", pageData{Title: "Sign in", Message: "Invalid email or password."})
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: token, Path: "/",
		HttpOnly: true, Secure: s.cfg.CookieSecure, SameSite: http.SameSiteLaxMode,
		MaxAge: 7 * 24 * 3600,
	})
	_ = p
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		_ = s.auth.Logout(r.Context(), c.Value)
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true})
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func (s *Server) stubPage(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, "stub.html", pageData{Title: "ORYN Desk", Body: stubBody(r.URL.Path)})
}

func stubBody(path string) string {
	switch path {
	case "/inbox":
		return "Inbox (L6/L7)"
	case "/properties":
		return "Properties (L3/L7)"
	case "/action-items":
		return "Action items (L6/L7)"
	case "/settings":
		return "Settings (L1/L7)"
	case "/sandbox":
		return "Sandbox (L5/L7)"
	default:
		return "Coming in a later lane."
	}
}

func (s *Server) mockWebhook(w http.ResponseWriter, _ *http.Request) {
	if !s.cfg.MockPMSEnabled {
		writeText(w, http.StatusNotFound, "not found\n")
		return
	}
	writeText(w, http.StatusAccepted, "accepted\n")
}
