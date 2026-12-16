package web

import (
	"fmt"
	"html/template"
	"net/http"
	"sync"
	"time"

	"github.com/wari-sul/oryn-desk/internal/ai"
	"github.com/wari-sul/oryn-desk/internal/knowledge"
	syncsvc "github.com/wari-sul/oryn-desk/internal/sync"
	"github.com/wari-sul/oryn-desk/internal/workflow"
)

// dashboardData is the shared view model for L7 pages.
type dashboardData struct {
	Title     string
	Principal *Principal
	CSRFToken string
	Message   string
	Body      string
	Error     string

	// Team members, action items, and audit labels stored per render.
	Memberships []MembershipInfo

	// AuditTargets maps audit entry IDs to readable target labels, so the
	// audit table never shows bare UUIDs (#30 follow-up).
	AuditTargets map[string]string

	Conversations []workflow.ConversationSummary
	Detail        *workflow.ConversationDetail
	// SimulateQueued marks a just-simulated thread so the template can
	// offer a one-shot delayed refresh while the draft job runs.
	SimulateQueued bool

	// Inbox enrichment for the three-pane layout.
	PropertyTimezone string
	PendingDraft     *workflow.DraftView
	FailedMessages   []workflow.MessageView
	ActorNames       map[string]string

	Properties      []propertyView
	Property        *propertyView
	KnowledgeFields map[string]string
	KnowledgeItems  []knowledge.StructuredKnowledge
	FreeText        string

	// Properties UI: time zone picker, knowledge sections, import preview,
	// one-time simulation code, simulation codes per conversation, and the
	// still-missing setup checklist.
	Timezones     []string
	Channels      []string
	Sections      []knowledge.Section
	Missing       []string
	ImportPreview *importPreview
	ImportError   string
	TestBooking   *testBookingResult
	TestLinks     []workflow.TestLinkView
	// HasForm and HasFreeText mark legacy knowledge rows: the structured
	// and SOP editors render only when their own source exists, so a
	// host-only section can never be saved as a guest-visible legacy row.
	HasForm        bool
	HasFreeText    bool
	HasIntegration bool

	// ActionTimezones maps action item IDs to their property time zone
	// so item times render in the property zone, never bare UTC (#30).
	ActionTimezones map[string]string

	Actions  []workflow.ActionItemView
	OpenOnly bool
	Filter   string

	Integrations []integrationView
	Members      []memberView
	Audit        []workflow.AuditEntryView
	HostTone     string
	SyncReport   *syncsvc.SyncReport

	Reservations []reservationView
	Sandbox      *ai.TurnResult
	SandboxInput sandboxInputView
	EvalResults  []ai.EvalResult

	// Dashboard attention sections.
	DashboardDrafts   []dashboardDraftItem
	DashboardUrgent   []workflow.ActionItemView
	DashboardOpen     []workflow.ActionItemView
	DashboardCheckins []reservationView
	LastSyncAt        *string
	LastSyncText      string
}

type sandboxInputView struct {
	PropertyID    string
	ReservationID string
	Message       string
	Language      string
	HostTone      string
	PreCheckin    bool
}

// importPreview is one parsed markdown import awaiting the host's pick.
type importPreview struct {
	Filename string
	Raw      string
	Sections []knowledge.ParsedSection
}

// testBookingResult is the one-time guest simulation code for a property.
type testBookingResult struct {
	Code      string
	Status    string
	ExpiresAt time.Time
}

// Memberships lets layout.html render on the legacy pageData path (login/home).
func (pageData) Memberships() []MembershipInfo { return nil }

var (
	dashboardTmplCache map[string]*template.Template
	dashboardTmplErr   error
	dashboardTmplOnce  sync.Once
)

func parseDashboardTemplates() (map[string]*template.Template, error) {
	out := map[string]*template.Template{}
	names := []string{
		"dashboard.html", "inbox.html", "properties.html", "property_detail.html",
		"action_items.html", "settings.html", "sandbox.html",
	}
	for _, name := range names {
		t, err := template.New(name).Funcs(templateFuncMap()).ParseFS(templatesFS,
			"templates/layout.html", "templates/partials.html", "templates/"+name)
		if err != nil {
			return nil, err
		}
		out[name] = t
	}
	return out, nil
}

func dashboardTemplates() (map[string]*template.Template, error) {
	dashboardTmplOnce.Do(func() {
		dashboardTmplCache, dashboardTmplErr = parseDashboardTemplates()
	})
	return dashboardTmplCache, dashboardTmplErr
}

func (s *Server) prepareDashboardData(r *http.Request, data dashboardData, includeMemberships bool) dashboardData {
	if data.Principal == nil {
		data.Principal = PrincipalFromContext(r.Context())
	}
	if data.Principal != nil {
		data.CSRFToken = data.Principal.CSRFToken
		if includeMemberships && data.Memberships == nil && s.auth != nil {
			if ms, err := s.auth.ListMemberships(r.Context(), data.Principal.UserID); err == nil {
				data.Memberships = ms
			}
		}
	}
	if data.KnowledgeFields == nil {
		data.KnowledgeFields = map[string]string{}
	}
	if data.HostTone == "" {
		data.HostTone = "warm_professional"
	}
	if data.Filter == "" {
		if data.OpenOnly {
			data.Filter = "open"
		} else {
			data.Filter = "all"
		}
	}
	return data
}

func (s *Server) renderDashboard(w http.ResponseWriter, r *http.Request, name string, data dashboardData) {
	data = s.prepareDashboardData(r, data, true)
	tmpls, err := dashboardTemplates()
	if err != nil {
		s.writeInternalError(w, r, "web: render dashboard", err)
		return
	}
	t := tmpls[name]
	if t == nil {
		s.writeInternalError(w, r, "web: render dashboard", fmt.Errorf("template %q not found", name))
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := t.ExecuteTemplate(w, name, data); err != nil {
		s.writeInternalError(w, r, "web: render dashboard", err)
	}
}

func (s *Server) renderPartial(w http.ResponseWriter, r *http.Request, define string, data dashboardData) {
	data = s.prepareDashboardData(r, data, false)
	tmpls, err := dashboardTemplates()
	if err != nil {
		s.writeInternalError(w, r, "web: render partial", err)
		return
	}
	// Any parsed page set contains partials.html.
	var t *template.Template
	for _, cand := range tmpls {
		t = cand
		break
	}
	if t == nil || t.Lookup(define) == nil {
		s.writeInternalError(w, r, "web: render partial", fmt.Errorf("template %q not found", define))
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := t.ExecuteTemplate(w, define, data); err != nil {
		s.writeInternalError(w, r, "web: render partial", err)
	}
}

func isHTMX(r *http.Request) bool {
	return r.Header.Get("HX-Request") != ""
}

func (s *Server) postSuccess(w http.ResponseWriter, r *http.Request, redirectTo, partial string, data dashboardData) {
	if isHTMX(r) {
		if partial != "" {
			s.renderPartial(w, r, partial, data)
			return
		}
		w.Header().Set("HX-Redirect", redirectTo)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(w, r, redirectTo, http.StatusSeeOther)
}
