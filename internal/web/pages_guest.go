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

// registerGuestRoutes wires the no-login guest thread pages. The token is a
// path secret: it is redacted in logs (sanitizedPath) and never used in a
// metric label, and guest responses carry no-referrer plus noindex.
func (s *Server) registerGuestRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /t/{token}", s.guestPage)
	mux.HandleFunc("GET /t/{token}/feed", s.guestFeed)
	mux.HandleFunc("POST /t/{token}/messages", s.guestPost)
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
		for _, name := range []string{"guest_chat.html", "guest_unknown.html"} {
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

// guestData is the view model for the standalone guest thread page.
type guestData struct {
	Token             string
	PropertyName      string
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

func guestDataFromThread(token string, thread workflow.TestThread) guestData {
	d := guestData{
		Token:             token,
		PropertyName:      thread.PropertyName,
		ReservationStatus: thread.ReservationStatus,
		PollIntervalMs:    4000,
	}
	if d.PropertyName == "" {
		d.PropertyName = "Your stay"
	}
	if thread.CheckIn != nil {
		d.CheckIn = thread.CheckIn.UTC().Format("Jan 2, 2006")
	}
	if thread.CheckOut != nil {
		d.CheckOut = thread.CheckOut.UTC().Format("Jan 2, 2006")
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
			At:   m.CreatedAt.UTC().Format("Jan 2, 15:04"),
		})
	}
	if n := len(thread.Messages); n > 0 {
		d.LastFromGuest = thread.Messages[n-1].Direction == "inbound"
	}
	return d
}

func (s *Server) guestToken(w http.ResponseWriter, r *http.Request) (string, bool) {
	token := strings.TrimSpace(r.PathValue("token"))
	if token == "" {
		s.renderGuestUnknown(w, r)
		return "", false
	}
	return token, true
}

func (s *Server) renderGuestUnknown(w http.ResponseWriter, r *http.Request) {
	guestHeaders(w)
	w.WriteHeader(http.StatusNotFound)
	tmpls, err := guestTemplates()
	if err != nil {
		s.writeInternalError(w, r, "web: render guest unknown", err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := tmpls["guest_unknown.html"].ExecuteTemplate(w, "guest_unknown.html", nil); err != nil {
		s.writeInternalError(w, r, "web: render guest unknown", err)
	}
}

func (s *Server) guestPage(w http.ResponseWriter, r *http.Request) {
	token, ok := s.guestToken(w, r)
	if !ok {
		return
	}
	thread, err := s.testchat.ListTestThread(r.Context(), token)
	if err != nil {
		if errors.Is(err, workflow.ErrTestLinkNotFound) {
			s.renderGuestUnknown(w, r)
			return
		}
		s.writeInternalError(w, r, "web: load guest thread", err)
		return
	}
	s.renderGuest(w, r, "guest_chat.html", guestDataFromThread(token, thread))
}

// guestFeedJSON is the polling payload. Drafts and internal rows never
// leave the server: ListTestThread already filters to inbound plus sent.
func (s *Server) guestFeed(w http.ResponseWriter, r *http.Request) {
	token, ok := s.guestToken(w, r)
	if !ok {
		return
	}
	thread, err := s.testchat.ListTestThread(r.Context(), token)
	if err != nil {
		if errors.Is(err, workflow.ErrTestLinkNotFound) {
			guestHeaders(w)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"link unavailable"}` + "\n"))
			return
		}
		s.writeInternalError(w, r, "web: load guest feed", err)
		return
	}
	data := guestDataFromThread(token, thread)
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

// validGuestPostOrigin rejects cross-site posts to the public endpoint.
// Guests carry no session, so the Origin or Referer must match this host.
// Some browsers send "null" (or no Origin at all) on same-origin form
// posts; then the browser-asserted Sec-Fetch-Site decides, since pages
// cannot spoof it and opaque origins always report cross-site.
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
	token, ok := s.guestToken(w, r)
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
		s.renderGuestError(w, r, token, http.StatusBadRequest, "Write a message first.")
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
	if _, err := s.testchat.PostGuestMessage(r.Context(), token, body, lang); err != nil {
		switch {
		case errors.Is(err, workflow.ErrTestLinkNotFound):
			s.renderGuestUnknown(w, r)
			return
		case errors.Is(err, workflow.ErrValidation):
			s.renderGuestError(w, r, token, http.StatusBadRequest, "That message could not be sent. Keep it shorter and try again.")
			return
		case errors.Is(err, workflow.ErrRateLimited):
			w.Header().Set("Retry-After", "60")
			s.renderGuestError(w, r, token, http.StatusTooManyRequests, "You are sending messages too quickly. Wait a little and try again.")
			return
		default:
			s.writeInternalError(w, r, "web: post guest message", err)
			return
		}
	}
	guestHeaders(w)
	http.Redirect(w, r, "/t/"+token, http.StatusSeeOther)
}

// renderGuestError reloads the thread with a friendly inline error.
func (s *Server) renderGuestError(w http.ResponseWriter, r *http.Request, token string, status int, msg string) {
	thread, err := s.testchat.ListTestThread(r.Context(), token)
	if err != nil {
		if errors.Is(err, workflow.ErrTestLinkNotFound) {
			s.renderGuestUnknown(w, r)
			return
		}
		s.writeInternalError(w, r, "web: reload guest thread", err)
		return
	}
	data := guestDataFromThread(token, thread)
	data.Error = msg
	w.WriteHeader(status)
	s.renderGuest(w, r, "guest_chat.html", data)
}
