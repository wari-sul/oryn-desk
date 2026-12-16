package web

import (
	"encoding/json"
	"errors"
	"html/template"
	"net/http"
	"strings"
	"sync"

	"github.com/wari-sul/oryn-desk/internal/workflow"
)

// Guest simulation sign-in. Guests never use a secret URL: they sign in
// with a short access code at /guest, which is kept in an HttpOnly cookie
// scoped to /guest. No code ever appears in a URL, a log, or a label.

// guestCookieName carries the guest access code. The cookie is scoped to
// /guest so browsers never send it anywhere else.
const guestCookieName = "oryn_guest_code"

func (s *Server) registerGuestRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /guest", s.guestPage)
	mux.HandleFunc("POST /guest/sign-in", s.guestSignIn)
	mux.HandleFunc("POST /guest/sign-out", s.guestSignOut)
	mux.HandleFunc("GET /guest/feed", s.guestFeed)
	mux.HandleFunc("POST /guest/messages", s.guestPost)
}

// guestHeaders locks down every guest response: no referrer leakage, no
// caching, no indexing, while keeping the global CSP untouched.
func guestHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Robots-Tag", "noindex, nofollow")
	h.Set("Cache-Control", "no-store")
}

var (
	guestTmplCache map[string]*template.Template
	guestTmplErr   error
	guestTmplOnce  sync.Once
)

func guestTemplates() (map[string]*template.Template, error) {
	guestTmplOnce.Do(func() {
		out := map[string]*template.Template{}
		for _, name := range []string{"guest_chat.html", "guest_signin.html"} {
			t, err := template.New(name).Funcs(templateFuncMap()).ParseFS(templatesFS, "templates/"+name)
			if err != nil {
				guestTmplErr = err
				return
			}
			out[name] = t
		}
		guestTmplCache = out
	})
	return guestTmplCache, guestTmplErr
}

func (s *Server) renderGuest(w http.ResponseWriter, r *http.Request, name string, data guestData) {
	guestHeaders(w)
	tmpls, err := guestTemplates()
	if err != nil {
		s.writeInternalError(w, r, "web: render guest page", err)
		return
	}
	t := tmpls[name]
	if t == nil {
		s.writeInternalError(w, r, "web: render guest page", errNoGuestTemplate)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := t.ExecuteTemplate(w, name, data); err != nil {
		s.writeInternalError(w, r, "web: render guest page", err)
	}
}

var errNoGuestTemplate = errors.New("web: guest template not found")

// guestData is the view model for the standalone guest simulation pages.
// Channel is filled once the backend exposes the thread channel.
type guestData struct {
	PropertyName      string
	Channel           string
	ReservationStatus string
	CheckIn           string
	CheckOut          string
	Messages          []guestMessage
	LastFromGuest     bool
	PollIntervalMs    int
	Error             string
}

type guestMessage struct {
	ID   string `json:"id"`
	From string `json:"from"`
	Body string `json:"body"`
	At   string `json:"at"`
}

func guestDataFromThread(thread workflow.TestThread) guestData {
	loc := loadLocation(thread.Timezone)
	d := guestData{
		PropertyName:      thread.PropertyName,
		Channel:           thread.Channel,
		ReservationStatus: thread.ReservationStatus,
		PollIntervalMs:    4000,
	}
	if d.PropertyName == "" {
		d.PropertyName = "Your stay"
	}
	if thread.CheckIn != nil {
		d.CheckIn = thread.CheckIn.In(loc).Format("Jan 2, 2006")
	}
	if thread.CheckOut != nil {
		d.CheckOut = thread.CheckOut.In(loc).Format("Jan 2, 2006")
	}
	for _, m := range thread.Messages {
		from := "host"
		if m.Direction == "inbound" {
			from = "guest"
		}
		d.Messages = append(d.Messages, guestMessage{
			ID:   m.ID.String(),
			From: from,
			Body: m.Body,
			At:   m.CreatedAt.In(loc).Format("Jan 2, 15:04"),
		})
	}
	if n := len(thread.Messages); n > 0 {
		d.LastFromGuest = thread.Messages[n-1].Direction == "inbound"
	}
	return d
}

// guestCode reads the access code from the guest cookie, normalized for
// typed-letter confusion (see normalizeGuestCode). Empty when the guest
// has not signed in.
func guestCode(r *http.Request) string {
	c, err := r.Cookie(guestCookieName)
	if err != nil || c == nil {
		return ""
	}
	return normalizeGuestCode(c.Value)
}

// normalizeGuestCode uppercases typed codes and maps commonly confused
// letters to their digit lookalikes (O to 0, I and L to 1), matching the
// backend Crockford-style alphabet so guests are not rejected for glyph
// confusion. Dashes and spaces survive; the backend strips them.
func normalizeGuestCode(code string) string {
	upper := strings.ToUpper(strings.TrimSpace(code))
	return strings.NewReplacer("O", "0", "I", "1", "L", "1").Replace(upper)
}

func setGuestCode(w http.ResponseWriter, r *http.Request, secure bool, code string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name: guestCookieName, Value: code, Path: "/guest",
		HttpOnly: true, Secure: secure, SameSite: http.SameSiteLaxMode,
		MaxAge: maxAge,
	})
}

func clearGuestCode(w http.ResponseWriter, r *http.Request, secure bool) {
	setGuestCode(w, r, secure, "", -1)
}

// guestThread resolves the signed-in guest thread. Wrong, expired, and
// revoked codes are indistinguishable and all render the sign-in page with
// one generic error.
func (s *Server) guestThread(w http.ResponseWriter, r *http.Request) (workflow.TestThread, string, bool) {
	code := guestCode(r)
	if code == "" {
		s.renderGuest(w, r, "guest_signin.html", guestData{})
		return workflow.TestThread{}, "", false
	}
	thread, err := s.testchat.ListTestThread(r.Context(), code)
	if err != nil {
		if errors.Is(err, workflow.ErrTestLinkNotFound) {
			clearGuestCode(w, r, s.cfg.CookieSecure)
			s.renderGuest(w, r, "guest_signin.html", guestData{Error: "That code is not valid. Ask your host for a fresh one."})
			return workflow.TestThread{}, "", false
		}
		s.writeInternalError(w, r, "web: load guest thread", err)
		return workflow.TestThread{}, "", false
	}
	return thread, code, true
}

func (s *Server) guestPage(w http.ResponseWriter, r *http.Request) {
	thread, _, ok := s.guestThread(w, r)
	if !ok {
		return
	}
	s.renderGuest(w, r, "guest_chat.html", guestDataFromThread(thread))
}

// guestSignIn exchanges an access code for the guest cookie. Attempts are
// rate limited per code and per IP with one generic error for every
// failure, so codes cannot be enumerated by timing or message.
func (s *Server) guestSignIn(w http.ResponseWriter, r *http.Request) {
	if !validGuestPostOrigin(r) {
		guestHeaders(w)
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		guestHeaders(w)
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	code := normalizeGuestCode(r.FormValue("code"))
	ip := clientIP(r)
	if code == "" || !s.loginLimiter.allow(ip, code) {
		if code != "" {
			w.Header().Set("Retry-After", "60")
			s.renderGuest(w, r, "guest_signin.html", guestData{Error: "Too many attempts. Wait a little and try again."})
			return
		}
		s.renderGuest(w, r, "guest_signin.html", guestData{Error: "Enter the access code from your host."})
		return
	}
	if _, err := s.testchat.ListTestThread(r.Context(), code); err != nil {
		s.loginLimiter.recordFailure(ip, code)
		if errors.Is(err, workflow.ErrTestLinkNotFound) {
			s.renderGuest(w, r, "guest_signin.html", guestData{Error: "That code is not valid. Ask your host for a fresh one."})
			return
		}
		s.writeInternalError(w, r, "web: guest sign in", err)
		return
	}
	s.loginLimiter.recordSuccess(code)
	setGuestCode(w, r, s.cfg.CookieSecure, code, 0)
	guestHeaders(w)
	http.Redirect(w, r, "/guest", http.StatusSeeOther)
}

func (s *Server) guestSignOut(w http.ResponseWriter, r *http.Request) {
	if !validGuestPostOrigin(r) {
		guestHeaders(w)
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	clearGuestCode(w, r, s.cfg.CookieSecure)
	guestHeaders(w)
	http.Redirect(w, r, "/guest", http.StatusSeeOther)
}

// guestFeed is the polling payload. Drafts and internal rows never leave
// the server: ListTestThread already filters to inbound plus sent.
func (s *Server) guestFeed(w http.ResponseWriter, r *http.Request) {
	thread, _, ok := s.guestThreadFeed(w, r)
	if !ok {
		return
	}
	data := guestDataFromThread(thread)
	out := map[string]any{
		"messages":        data.Messages,
		"last_from_guest": data.LastFromGuest,
	}
	if out["messages"] == nil {
		out["messages"] = []guestMessage{}
	}
	guestHeaders(w)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

func (s *Server) guestThreadFeed(w http.ResponseWriter, r *http.Request) (workflow.TestThread, string, bool) {
	code := guestCode(r)
	if code == "" {
		guestHeaders(w)
		http.Error(w, "not found", http.StatusNotFound)
		return workflow.TestThread{}, "", false
	}
	thread, err := s.testchat.ListTestThread(r.Context(), code)
	if err != nil {
		if errors.Is(err, workflow.ErrTestLinkNotFound) {
			guestHeaders(w)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"that code is not valid"}` + "\n"))
			return workflow.TestThread{}, "", false
		}
		s.writeInternalError(w, r, "web: load guest feed", err)
		return workflow.TestThread{}, "", false
	}
	return thread, code, true
}

// validGuestPostOrigin rejects cross-site posts to the guest endpoint.
// Guests carry no session cookie for the app, so the Origin or Referer
// must match this host. Some browsers send "null" (or no Origin at all)
// on same-origin form posts; then the browser-asserted Sec-Fetch-Site
// decides, since pages cannot spoof it and opaque origins always report
// cross-site.
func validGuestPostOrigin(r *http.Request) bool {
	site := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")))
	if site == "cross-site" {
		return false
	}
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" && origin != "null" {
		return sameHostURL(origin, r.Host)
	}
	if referer := strings.TrimSpace(r.Header.Get("Referer")); referer != "" {
		return sameHostURL(referer, r.Host)
	}
	return site == "same-origin"
}

func (s *Server) guestPost(w http.ResponseWriter, r *http.Request) {
	thread, code, ok := s.guestThreadPost(w, r)
	if !ok {
		return
	}
	if !validGuestPostOrigin(r) {
		guestHeaders(w)
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		guestHeaders(w)
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	body := strings.TrimSpace(r.FormValue("body"))
	if body == "" {
		s.renderGuestPostError(w, r, thread, http.StatusBadRequest, "Write a message first.")
		return
	}
	// Only known languages are forwarded; anything else stays empty so
	// the service falls back to the test booking guest's language.
	lang := strings.ToLower(strings.TrimSpace(r.FormValue("language")))
	switch lang {
	case "en", "es", "fr":
	default:
		lang = ""
	}
	if _, err := s.testchat.PostGuestMessage(r.Context(), code, body, lang); err != nil {
		switch {
		case errors.Is(err, workflow.ErrTestLinkNotFound):
			clearGuestCode(w, r, s.cfg.CookieSecure)
			s.renderGuest(w, r, "guest_signin.html", guestData{Error: "That code is not valid. Ask your host for a fresh one."})
			return
		case errors.Is(err, workflow.ErrValidation):
			s.renderGuestPostError(w, r, thread, http.StatusBadRequest, "That message could not be sent. Keep it shorter and try again.")
			return
		case errors.Is(err, workflow.ErrRateLimited):
			w.Header().Set("Retry-After", "60")
			s.renderGuestPostError(w, r, thread, http.StatusTooManyRequests, "You are sending messages too quickly. Wait a little and try again.")
			return
		default:
			s.writeInternalError(w, r, "web: post guest message", err)
			return
		}
	}
	guestHeaders(w)
	http.Redirect(w, r, "/guest", http.StatusSeeOther)
}

func (s *Server) guestThreadPost(w http.ResponseWriter, r *http.Request) (workflow.TestThread, string, bool) {
	code := guestCode(r)
	if code == "" {
		guestHeaders(w)
		http.Redirect(w, r, "/guest", http.StatusSeeOther)
		return workflow.TestThread{}, "", false
	}
	thread, err := s.testchat.ListTestThread(r.Context(), code)
	if err != nil {
		if errors.Is(err, workflow.ErrTestLinkNotFound) {
			clearGuestCode(w, r, s.cfg.CookieSecure)
			s.renderGuest(w, r, "guest_signin.html", guestData{Error: "That code is not valid. Ask your host for a fresh one."})
			return workflow.TestThread{}, "", false
		}
		s.writeInternalError(w, r, "web: load guest thread", err)
		return workflow.TestThread{}, "", false
	}
	return thread, code, true
}

// renderGuestPostError reloads the thread with a friendly inline error.
func (s *Server) renderGuestPostError(w http.ResponseWriter, r *http.Request, thread workflow.TestThread, status int, msg string) {
	data := guestDataFromThread(thread)
	data.Error = msg
	w.WriteHeader(status)
	s.renderGuest(w, r, "guest_chat.html", data)
}
