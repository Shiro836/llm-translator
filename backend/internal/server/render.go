package server

import (
	"context"
	"embed"
	"fmt"
	"html/template"
	"log/slog"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/vearutop/statigz"

	"github.com/forsen/llm_translator/internal/auth"
	"github.com/forsen/llm_translator/internal/domain"
	"github.com/forsen/llm_translator/internal/rbac"
	"github.com/google/uuid"
)

//go:embed templates/* static/*
var assets embed.FS

var navIcons = map[string]template.HTML{
	"home":      `<svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"><path d="M3 9l9-7 9 7v11a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z"/><polyline points="9,22 9,12 15,12 15,22"/></svg>`,
	"library":   `<svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"><path d="M12 6.253v13m0-13C10.832 5.477 9.246 5 7.5 5S4.168 5.477 3 6.253v13C4.168 18.477 5.754 18 7.5 18s3.332.477 4.5 1.253m0-13C13.168 5.477 14.754 5 16.5 5c1.747 0 3.332.477 4.5 1.253v13C19.832 18.477 18.247 18 16.5 18c-1.746 0-3.332.477-4.5 1.253"/></svg>`,
	"originals": `<svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="12" r="10"/><path d="M2 12h20M12 2a15.3 15.3 0 0 1 4 10 15.3 15.3 0 0 1-4 10 15.3 15.3 0 0 1-4-10 15.3 15.3 0 0 1 4-10z"/></svg>`,
	"sources":   `<svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"><path d="M21 12a9 9 0 0 1-9 9m9-9a9 9 0 0 0-9-9m9 9H3m9 9a9 9 0 0 1-9-9m9 9c1.657 0 3-4.03 3-9s-1.343-9-3-9m0 18c-1.657 0-3-4.03-3-9s1.343-9 3-9m-9 9a9 9 0 0 1 9-9"/></svg>`,
	"endpoints": `<svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"><path d="M4 14a1 1 0 0 1-.78-1.63l9.9-10.2a.5.5 0 0 1 .86.46l-1.92 6.02A1 1 0 0 0 13 10h7a1 1 0 0 1 .78 1.63l-9.9 10.2a.5.5 0 0 1-.86-.46l1.92-6.02A1 1 0 0 0 11 14z"/></svg>`,
	"jobs":      `<svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"><path d="M22 12h-4l-3 9L9 3l-3 9H2"/></svg>`,
	"admin":     `<svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"><path d="M12.22 2h-.44a2 2 0 0 0-2 2v.18a2 2 0 0 1-1 1.73l-.43.25a2 2 0 0 1-2 0l-.15-.08a2 2 0 0 0-2.73.73l-.22.38a2 2 0 0 0 .73 2.73l.15.1a2 2 0 0 1 1 1.72v.51a2 2 0 0 1-1 1.74l-.15.09a2 2 0 0 0-.73 2.73l.22.38a2 2 0 0 0 2.73.73l.15-.08a2 2 0 0 1 2 0l.43.25a2 2 0 0 1 1 1.73V20a2 2 0 0 0 2 2h.44a2 2 0 0 0 2-2v-.18a2 2 0 0 1 1-1.73l.43-.25a2 2 0 0 1 2 0l.15.08a2 2 0 0 0 2.73-.73l.22-.39a2 2 0 0 0-.73-2.73l-.15-.08a2 2 0 0 1-1-1.74v-.5a2 2 0 0 1 1-1.74l.15-.09a2 2 0 0 0 .73-2.73l-.22-.38a2 2 0 0 0-2.73-.73l-.15.08a2 2 0 0 1-2 0l-.43-.25a2 2 0 0 1-1-1.73V4a2 2 0 0 0-2-2z"/><circle cx="12" cy="12" r="3"/></svg>`,
	"profile":   `<svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"><path d="M19 21v-2a4 4 0 0 0-4-4H9a4 4 0 0 0-4 4v2"/><circle cx="12" cy="7" r="4"/></svg>`,
	"login":     `<svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"><path d="M15 3h4a2 2 0 0 1 2 2v14a2 2 0 0 1-2 2h-4"/><polyline points="10,17 15,12 10,7"/><line x1="15" y1="12" x2="3" y2="12"/></svg>`,
	"logout":    `<svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"><path d="M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4"/><polyline points="16,17 21,12 16,7"/><line x1="21" y1="12" x2="9" y2="12"/></svg>`,
}

var templateFuncs = template.FuncMap{
	"icon": func(name string) template.HTML {
		if svg, ok := navIcons[name]; ok {
			return svg
		}
		return ""
	},
	"add":      func(a, b int) int { return a + b },
	"subtract": func(a, b int) int { return a - b },
	"percent": func(part, total int) int {
		if total == 0 {
			return 0
		}
		return int(math.Round(float64(part) / float64(total) * 100))
	},
	"deref": func(s *string) string {
		if s == nil {
			return ""
		}
		return *s
	},
	"derefInt": func(p *int) int {
		if p == nil {
			return 0
		}
		return *p
	},
	"sourceURLSite": func(s *string) string {
		if s == nil {
			return ""
		}
		for i, c := range *s {
			if c == '/' {
				return (*s)[:i]
			}
		}
		return *s
	},
	"sourceURLBook": func(s *string) string {
		if s == nil {
			return ""
		}
		for i, c := range *s {
			if c == '/' {
				return (*s)[i+1:]
			}
		}
		return ""
	},
	"timeago": func(t time.Time) string {
		d := time.Since(t)
		switch {
		case d < time.Minute:
			return "just now"
		case d < time.Hour:
			m := int(d.Minutes())
			if m == 1 {
				return "1 min ago"
			}
			return fmt.Sprintf("%d min ago", m)
		case d < 24*time.Hour:
			h := int(d.Hours())
			if h == 1 {
				return "1 hour ago"
			}
			return fmt.Sprintf("%d hours ago", h)
		default:
			days := int(d.Hours() / 24)
			if days == 1 {
				return "1 day ago"
			}
			return fmt.Sprintf("%d days ago", days)
		}
	},
	"joinStrings": strings.Join,
	// §3.18: "И Линь Фэн · Р Линь Фэна · …" — the six case forms with their
	// Russian labels, in the fixed case order.
	"labelledForms": func(d domain.Declension) string {
		parts := make([]string, 0, len(d))
		for i, f := range d {
			if i < domain.CaseCount {
				parts = append(parts, domain.CaseLabels[i]+" "+f)
				continue
			}
			parts = append(parts, f)
		}
		return strings.Join(parts, " · ")
	},
	"derefGlossaryCategory": func(c *domain.GlossaryCategory) string {
		if c == nil {
			return ""
		}
		return string(*c)
	},
}

type NavItem struct {
	Path   string
	Label  string
	Icon   string // SVG id for the icon
	Action string // required action (empty = public)
	Res    string // required resource type (empty = public)
	Group  string // group header (empty = ungrouped / primary)
}

var allNavItems = []NavItem{
	// Primary (shown in bottom tabs on mobile + top of sidebar on desktop)
	{Path: "/", Label: "Home", Icon: "home"},
	{Path: "/library", Label: "Library", Icon: "library"},

	// Browse
	{Path: "/originals", Label: "Originals", Icon: "originals", Group: "Browse"},

	// Manage (role-gated)
	{Path: "/sites", Label: "Sources", Icon: "sources", Action: rbac.ActionWrite, Res: rbac.ResOriginal, Group: "Manage"},
	{Path: "/endpoints", Label: "Endpoints", Icon: "endpoints", Action: rbac.ActionManage, Res: rbac.ResEndpoint, Group: "Manage"},
	{Path: "/jobs", Label: "Jobs", Icon: "jobs", Group: "Manage"},

	// System
	{Path: "/admin", Label: "Admin", Icon: "admin", Action: rbac.ActionManage, Res: rbac.ResRole, Group: "System"},
}

// UserInjector is called on every RenderPage to inject user data into template context.
// Returns true if a stale session was cleared (caller already wrote Set-Cookie).
type UserInjector func(w http.ResponseWriter, r *http.Request, data map[string]any)

type Renderer struct {
	templates  map[string]*template.Template
	partials   map[string]*template.Template
	injectUser UserInjector
}

// SetUserInjector sets the function used to inject user data into page templates.
func (r *Renderer) SetUserInjector(fn UserInjector) {
	r.injectUser = fn
}

func NewRenderer() (*Renderer, error) {
	r := &Renderer{
		templates: make(map[string]*template.Template),
		partials:  make(map[string]*template.Template),
	}

	// Collect partial files
	var partialFiles []string
	entries, err := assets.ReadDir("templates/partials")
	if err != nil {
		return nil, fmt.Errorf("read partials: %w", err)
	}
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".html") {
			partialFiles = append(partialFiles, "templates/partials/"+e.Name())
		}
	}

	// Parse each page template with layout + all partials
	pages, err := assets.ReadDir("templates/pages")
	if err != nil {
		return nil, fmt.Errorf("read pages: %w", err)
	}

	for _, page := range pages {
		if page.IsDir() || !strings.HasSuffix(page.Name(), ".html") {
			continue
		}

		name := strings.TrimSuffix(page.Name(), ".html")

		var files []string
		files = append(files, "templates/layouts/base.html")
		files = append(files, partialFiles...)
		files = append(files, "templates/pages/"+page.Name())

		t, err := template.New("base.html").Funcs(templateFuncs).ParseFS(assets, files...)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", name, err)
		}

		r.templates[name] = t
	}

	// Parse partials standalone (for htmx responses without layout).
	// All partial files are parsed together so they can reference each other.
	allPartials, err := template.New("").Funcs(templateFuncs).ParseFS(assets, partialFiles...)
	if err != nil {
		return nil, fmt.Errorf("parse partials: %w", err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".html") {
			continue
		}
		name := strings.TrimSuffix(e.Name(), ".html")
		r.partials[name] = allPartials
	}

	return r, nil
}

func (r *Renderer) RenderPartial(w http.ResponseWriter, name string, data any) {
	t, ok := r.partials[name]
	if !ok {
		http.Error(w, "partial not found: "+name, http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := t.ExecuteTemplate(w, name, data); err != nil {
		slog.Error("render partial failed", "partial", name, "error", err)
		http.Error(w, "render error", http.StatusInternalServerError)
	}
}

func (r *Renderer) RenderPage(w http.ResponseWriter, req *http.Request, name string, data any) {
	t, ok := r.templates[name]
	if !ok {
		http.Error(w, "template not found: "+name, http.StatusInternalServerError)
		return
	}

	// Inject shared template data.
	if m, ok := data.(map[string]any); ok {
		// NavPrimary/NavGroups are set by injectUser; seed with defaults
		// in case injectUser is nil.
		m["NavPrimary"] = []NavItem{}
		m["NavGroups"] = []NavGroup{}
		if r.injectUser != nil {
			r.injectUser(w, req, m)
		}
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := t.Execute(w, data); err != nil {
		slog.Error("render failed", "template", name, "error", err, "defined", t.DefinedTemplates())
		http.Error(w, "render error", http.StatusInternalServerError)
	}
}

func StaticHandler() http.Handler {
	return statigz.FileServer(assets, statigz.FSPrefix("static"))
}

// UserFetcher resolves a user by ID (used by the user injector).
type UserFetcher interface {
	GetByID(ctx context.Context, id uuid.UUID) (*domain.User, error)
}

// NavGroup is a labelled group of nav items for sidebar/drawer rendering.
type NavGroup struct {
	Label string
	Items []NavItem
}

// NewUserInjector creates a UserInjector that reads the user from auth context,
// computes targeted permission booleans, and filters nav items.
func NewUserInjector(users UserFetcher, ac *rbac.Checker, providers []string) UserInjector {
	filterNav := func(ctx context.Context) (primary []NavItem, groups []NavGroup) {
		groupMap := make(map[string]*NavGroup)
		var groupOrder []string
		for _, item := range allNavItems {
			if item.Action != "" && !ac.Can(ctx, item.Action, item.Res, nil) {
				continue
			}
			if item.Group == "" {
				primary = append(primary, item)
				continue
			}
			g, ok := groupMap[item.Group]
			if !ok {
				g = &NavGroup{Label: item.Group}
				groupMap[item.Group] = g
				groupOrder = append(groupOrder, item.Group)
			}
			g.Items = append(g.Items, item)
		}
		for _, name := range groupOrder {
			groups = append(groups, *groupMap[name])
		}
		return
	}

	injectNav := func(ctx context.Context, data map[string]any) {
		primary, groups := filterNav(ctx)
		data["NavPrimary"] = primary
		data["NavGroups"] = groups
	}

	return func(w http.ResponseWriter, r *http.Request, data map[string]any) {
		data["AuthProviders"] = providers
		ctx := r.Context()

		userID, ok := auth.UserIDFromContext(ctx)
		if !ok {
			injectNav(ctx, data)
			return
		}

		user, err := users.GetByID(ctx, userID)
		if err != nil || user == nil {
			http.SetCookie(w, &http.Cookie{
				Name:     "session",
				Path:     "/",
				MaxAge:   -1,
				HttpOnly: true,
			})
			injectNav(ctx, data)
			return
		}

		data["CurrentUser"] = user
		injectNav(ctx, data)

		// Targeted permission booleans for templates.
		data["CanManageEndpoints"] = ac.Can(ctx, rbac.ActionManage, rbac.ResEndpoint, nil)
		data["CanManageJobs"] = ac.Can(ctx, rbac.ActionManage, rbac.ResJob, nil)
		data["CanWriteOriginal"] = ac.Can(ctx, rbac.ActionWrite, rbac.ResOriginal, nil)
		data["CanDeleteOriginal"] = ac.Can(ctx, rbac.ActionDelete, rbac.ResOriginal, nil)
		data["CanWriteTranslatedBook"] = ac.Can(ctx, rbac.ActionWrite, rbac.ResTranslatedBook, nil)
		data["CanDeleteTranslatedBook"] = ac.Can(ctx, rbac.ActionDelete, rbac.ResTranslatedBook, nil)
		data["CanManageRoles"] = ac.Can(ctx, rbac.ActionManage, rbac.ResRole, nil)
	}
}
