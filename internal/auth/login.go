package auth

import (
	"html/template"
	"net/http"
)

var loginPage = template.Must(template.New("login").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Sign in · swarmwatch</title>
<style>
body{font-family:system-ui,sans-serif;margin:0;min-height:100vh;display:grid;place-items:center;background:#f6f5f2;color:#1d1c1a}
@media (prefers-color-scheme:dark){body{background:#151513;color:#ecebe7}input{background:#22211e;color:inherit;border-color:#55524c}}
form{width:min(26rem,100% - 2rem);display:grid;gap:.75rem}
h1{font-size:1.25rem;margin:0 0 .5rem}
label{font-weight:600}
input{font:inherit;padding:.6rem;border:1px solid #b8b4ab;border-radius:6px}
button{font:inherit;padding:.6rem;border:0;border-radius:6px;background:#8a5a00;color:#fff;font-weight:600;cursor:pointer}
button:focus-visible,input:focus-visible{outline:3px solid #d99a1e;outline-offset:2px}
.err{color:#b3261e;margin:0}
.hint{font-size:.875rem;opacity:.8;margin:0}
</style></head>
<body><main><form method="post" action="/auth/login">
<h1>swarmwatch</h1>
{{if .Error}}<p class="err" role="alert">{{.Error}}</p>{{end}}
<label for="token">API token</label>
<input id="token" name="token" type="password" autocomplete="current-password" required autofocus>
<input type="hidden" name="next" value="{{.Next}}">
<button type="submit">Sign in</button>
<p class="hint">Ask your swarmwatch admin for a token. It is kept on the server; the browser only gets a session cookie.</p>
</form></main></body></html>
`))

// continuePage moves the browser on after an OIDC callback with a
// same-site navigation: a redirect straight from the callback would still
// count as cross-site (the chain began at the IdP), so the browser would
// withhold the SameSite=Strict session cookie and loop back to login.
var continuePage = template.Must(template.New("continue").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta http-equiv="refresh" content="0;url={{.Next}}">
<title>Signed in · swarmwatch</title></head>
<body style="font-family:system-ui,sans-serif;margin:2rem"><p>Signed in. <a href="{{.Next}}">Continue</a>.</p></body></html>
`))

func renderLogin(w http.ResponseWriter, code int, next, msg string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = loginPage.Execute(w, struct{ Next, Error string }{next, msg})
}

// login serves GET/POST /auth/login: the token form, or the start of the
// OIDC flow.
func (a *Authenticator) login(w http.ResponseWriter, r *http.Request) {
	switch a.cfg.Mode {
	case ModeToken:
		a.tokenLogin(w, r)
	case ModeOIDC:
		if r.Method != http.MethodGet {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		if a.rateLimited(w, r) {
			return
		}
		a.oidc.start(w, r, a)
	default:
		writeErr(w, http.StatusNotFound, "no login in auth mode "+string(a.cfg.Mode))
	}
}

func (a *Authenticator) tokenLogin(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		renderLogin(w, http.StatusOK, SafeNext(r.URL.Query().Get("next")), "")
		return
	case http.MethodPost:
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if a.rateLimited(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	tok := r.PostFormValue("token")
	next := SafeNext(r.PostFormValue("next"))
	e, ok := a.tokens.lookup(tok)
	if tok == "" || !ok {
		a.audit(r, nil, http.StatusUnauthorized, "login-failed")
		renderLogin(w, http.StatusUnauthorized, next, "That token is not valid.")
		return
	}
	s := &session{actor: a.actor("token", e.name), role: e.role, method: "token", tokenDigest: e.digest}
	id := a.sessions.create(s)
	a.setSessionCookie(w, r, id)
	a.audit(r, &Principal{Actor: s.actor, Role: s.role, Method: "token"}, http.StatusSeeOther, "login")
	http.Redirect(w, r, next, http.StatusSeeOther)
}

func (a *Authenticator) callback(w http.ResponseWriter, r *http.Request) {
	if a.cfg.Mode != ModeOIDC {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if a.rateLimited(w, r) {
		return
	}
	a.oidc.callback(w, r, a)
}

// logout serves POST /auth/logout. It needs the session's CSRF token.
func (a *Authenticator) logout(w http.ResponseWriter, r *http.Request) {
	if a.cfg.Mode != ModeToken && a.cfg.Mode != ModeOIDC {
		writeErr(w, http.StatusNotFound, "no logout in auth mode "+string(a.cfg.Mode))
		return
	}
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	c, err := sessionCookie(r)
	var s *session
	if err == nil {
		s = a.sessions.get(c.Value)
	}
	if s == nil {
		clearSessionCookies(w)
		http.Redirect(w, r, "/auth/login", http.StatusSeeOther)
		return
	}
	p := &Principal{Actor: s.actor, Role: s.role, Method: "session"}
	if !a.csrfOK(r, s, true) {
		a.audit(r, p, http.StatusForbidden, "csrf")
		writeErr(w, http.StatusForbidden, "missing or wrong CSRF token")
		return
	}
	a.sessions.delete(c.Value)
	clearSessionCookies(w)
	a.audit(r, p, http.StatusSeeOther, "logout")
	if a.oidc != nil {
		if u := a.oidc.endSessionURL(r.Context(), s.idToken); u != "" {
			http.Redirect(w, r, u, http.StatusSeeOther)
			return
		}
	}
	http.Redirect(w, r, "/auth/login", http.StatusSeeOther)
}
