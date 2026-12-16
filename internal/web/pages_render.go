package web

import (
	"fmt"
	"html/template"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"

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

	Memberships []MembershipInfo

	// AuditTargets maps audit entry IDs to readable target labels.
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

	Properties []propertyView
	Property   *propertyView

	// Properties UI: tabbed detail page, knowledge topics, legacy entries,
	// import preview, one-time test booking link, and missing checklist.
	Timezones        []string
	PropertyTab      string
	Sections         []knowledge.Section
	LegacyKnowledge  []legacyKnowledgeView
	AllTopicsCount   int
	TopicFilter      string
	TopicQuery       string
	TopicBackHref    string
	FilterAllHref    string
	FilterGuestsHref string
	FilterHostHref   string
	AddTopicHref     string
	SelectedTopic    *knowledge.Section
	SelectedLegacy   *legacyKnowledgeView
	NewTopicMode     bool
	DraftTitle       string
	HasSelectedPane  bool
	SuggestedTopics  []string
	FirstSectionID   string
	LastSectionID    string
	Missing          []missingItem
	ImportPreview    *importPreview
	ImportError      string
	TestBooking      *testBookingResult
	TestLinks        []workflow.TestLinkView
	HoldTopicOptions []holdTopicOption
	HoldTopicLabels  []string
	ChannelOptions   []channelOption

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

// missingItem names one setup gap and links to the tab or topic form that fixes it.
type missingItem struct {
	Label string
	Href  string
}

// legacyKnowledgeView renders an older form, free-text, or PMS import row read-only.
type legacyKnowledgeView struct {
	ID          uuid.UUID
	Title       string
	Source      string
	SourceLabel string
	Visibility  string
	Body        string
	UpdatedAt   time.Time
}

// importPreviewSection adds a short body snippet for the full-width import review list.
type importPreviewSection struct {
	Title        string
	FirstLines   string
	SuspectLines []string
}

// importPreview is one parsed markdown import awaiting the host's pick.
type importPreview struct {
	Filename string
	Raw      string
	Sections []importPreviewSection
}

// holdTopicOption renders one "Always ask me first" checkbox on the Replies tab.
type holdTopicOption struct {
	Value   string
	Label   string
	Checked bool
}

// channelOption renders one booking channel in the Simulate tab selector.
type channelOption struct {
	Value string
	Label string
}

// testBookingResult is the one-time guest access code and /guest sign-in URL.
type testBookingResult struct {
	Code         string
	GuestURL     string
	ChannelLabel string
	Status       string
	ExpiresAt    time.Time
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
