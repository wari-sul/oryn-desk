package web

import (
	"embed"
	"fmt"
	"html/template"
	"net/http"
)

//go:embed templates/*.html
var templatesFS embed.FS

//go:embed static
var staticFS embed.FS

const sessionCookie = "oryn_desk_session"

type pageData struct {
	Title     string
	Principal *Principal
	CSRFToken string
	Message   string
	Body      string
}

// Each page is parsed with the layout only, so the shared "content" define
// never collides across pages.
func parsePage(name string) (*template.Template, error) {
	return template.New(name).Funcs(templateFuncMap()).ParseFS(templatesFS, "templates/layout.html", "templates/"+name)
}

func parseTemplates() (map[string]*template.Template, error) {
	out := map[string]*template.Template{}
	for _, name := range []string{"login.html", "dashboard.html", "stub.html"} {
		t, err := parsePage(name)
		if err != nil {
			return nil, err
		}
		out[name] = t
	}
	return out, nil
}

func (s *Server) render(w http.ResponseWriter, r *http.Request, name string, data pageData) {
	if data.Principal == nil {
		data.Principal = PrincipalFromContext(r.Context())
	}
	if data.Principal != nil {
		data.CSRFToken = data.Principal.CSRFToken
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	t := s.tmpl[name]
	if t == nil {
		s.writeInternalError(w, r, "web: render page", fmt.Errorf("template %q not found", name))
		return
	}
	if err := t.ExecuteTemplate(w, name, data); err != nil {
		s.writeInternalError(w, r, "web: render page", err)
	}
}

func writeText(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}
