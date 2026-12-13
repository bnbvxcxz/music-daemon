// Package web defines the typed navigation and page-action model rendered by layout.html.
package web

// NavItem represents a single navigation link with an optional status badge.
type NavItem struct {
	Key       string
	Label     string
	Href      string
	Badge     int
	BadgeKind string // "" | "warn" | "err"
}

// NavSection groups related NavItems in the sidebar.
type NavSection struct {
	Title string
	Items []NavItem
}

// PageAction represents a standardized header action button/link.
type PageAction struct {
	Label    string
	Href     string
	Variant  string // "primary" | "secondary" | "danger"
	Disabled bool
	Title    string
}

// BuildNavSections returns the structured sidebar navigation sections,
// separating Library browsing from Monitoring & Acquisition.
func BuildNavSections(footer FooterStatus) []NavSection {
	actBadge := footer.PendingJobs
	actKind := ""
	if footer.FailedWanted > 0 {
		actBadge = footer.FailedWanted
		actKind = "err"
	}

	return []NavSection{
		{
			Title: "Library",
			Items: []NavItem{
				{Key: "home", Label: "Home", Href: "/"},
				{Key: "library", Label: "Music", Href: "/library"},
				{Key: "search", Label: "Search", Href: "/search"},
				{Key: "stats", Label: "Stats", Href: "/stats"},
			},
		},
		{
			Title: "Acquire",
			Items: []NavItem{
				{Key: "artists", Label: "Artists", Href: "/artists"},
				{Key: "queue", Label: "Queue", Href: "/activity", Badge: actBadge, BadgeKind: actKind},
				{Key: "import", Label: "Import", Href: "/import"},
			},
		},
		{
			Title: "Maintain",
			Items: []NavItem{
				{Key: "health", Label: "Health", Href: "/maintenance/health", Badge: footer.HealthCnt, BadgeKind: "err"},
				{Key: "duplicates", Label: "Duplicates", Href: "/duplicates"},
				{Key: "review", Label: "Review", Href: "/review", Badge: footer.ReviewCnt, BadgeKind: "warn"},
				{Key: "quarantine", Label: "Quarantine", Href: "/quarantine", Badge: footer.QuarantineCnt, BadgeKind: "warn"},
			},
		},
		{
			Title: "System",
			Items: []NavItem{
				{Key: "settings", Label: "Settings", Href: "/settings"},
				{Key: "audit", Label: "Audit", Href: "/audit"},
				{Key: "logs", Label: "Logs", Href: "/logs"},
			},
		},
	}
}
