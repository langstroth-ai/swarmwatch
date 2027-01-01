package auth

import (
	"fmt"
	"net/http"
	"strings"
)

// Role is a principal's access level. Roles are ordered: each one may do
// everything the ones below it may (ADR 0007 §2).
type Role int

const (
	// RoleNone grants nothing.
	RoleNone Role = iota
	// RoleViewer reads runs, agents, costs, alerts and /metrics.
	RoleViewer
	// RoleEditor also writes operational notes and mutes (smoker windows,
	// inspections).
	RoleEditor
	// RoleAdmin also changes billing accounts, plans and settings, posts
	// plan-window usage samples, and makes every write route not listed for
	// editors.
	RoleAdmin
)

func (r Role) String() string {
	switch r {
	case RoleViewer:
		return "viewer"
	case RoleEditor:
		return "editor"
	case RoleAdmin:
		return "admin"
	}
	return "none"
}

// ParseRole parses viewer, editor or admin. The empty string is RoleNone.
func ParseRole(s string) (Role, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "":
		return RoleNone, nil
	case "viewer":
		return RoleViewer, nil
	case "editor":
		return RoleEditor, nil
	case "admin":
		return RoleAdmin, nil
	}
	return RoleNone, fmt.Errorf("unknown role %q (want viewer, editor or admin)", s)
}

// editorRoutes are the writes an editor may make: notes and mutes. Every
// other state-changing route needs admin, so a route added later fails
// closed until it is listed here.
var editorRoutes = []struct{ method, pattern string }{
	{http.MethodPost, "/api/v1/colony/smoker"},
	{http.MethodDelete, "/api/v1/colony/smoker/*"},
	{http.MethodPost, "/api/v1/colony/inspections"},
	// POST /api/v1/plan-windows is deliberately absent: plan-usage samples
	// feed cost and alerts, so posting them is admin-only (ADR 0007 §2).
}

// Required returns the role a request needs: viewer for reads, editor for
// the listed notes and mutes, admin for every other write.
func Required(method, path string) Role {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return RoleViewer
	}
	for _, e := range editorRoutes {
		if e.method == method && matchPath(e.pattern, path) {
			return RoleEditor
		}
	}
	return RoleAdmin
}

// matchPath matches a path against a pattern whose "*" segments match one
// non-empty segment.
func matchPath(pattern, path string) bool {
	ps := strings.Split(pattern, "/")
	xs := strings.Split(path, "/")
	if len(ps) != len(xs) {
		return false
	}
	for i := range ps {
		if ps[i] == "*" {
			if xs[i] == "" {
				return false
			}
			continue
		}
		if ps[i] != xs[i] {
			return false
		}
	}
	return true
}

// RoleMapping maps IdP or proxy groups onto roles.
type RoleMapping struct {
	// Claim is the ID-token claim holding groups or roles (oidc). A dotted
	// path reaches a nested claim (realm_access.roles).
	Claim string
	// Admin, Editor and Viewer list the groups granting each role; the
	// highest match wins.
	Admin, Editor, Viewer []string
	// Default is the role when no group matches; RoleNone denies.
	Default Role
}

// Map returns the highest role any of groups grants.
func (m RoleMapping) Map(groups []string) Role {
	has := func(list []string) bool {
		for _, g := range groups {
			for _, l := range list {
				if g != "" && g == l {
					return true
				}
			}
		}
		return false
	}
	switch {
	case has(m.Admin):
		return RoleAdmin
	case has(m.Editor):
		return RoleEditor
	case has(m.Viewer):
		return RoleViewer
	}
	return m.Default
}

// SplitList splits a comma-separated list, trimming blanks.
func SplitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
