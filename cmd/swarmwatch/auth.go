package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/auth"
)

// authFlags are serve's -auth-* flags (ADR 0007). Secrets come from files
// only: the OIDC client secret, the API tokens and the metrics token.
type authFlags struct {
	mode, tokensDir, metricsTokenFile                 string
	allowUnauth                                       bool
	reload, sessionTTL, sessionIdle                   time.Duration
	issuer, clientID, clientSecretFile, redirectURL   string
	postLogout, scopes, audiences, algs               string
	rolesClaim, adminGroups, editorGroups, viewGroups string
	defaultRole                                       string
	proxyCIDRs, proxyUser, proxyGroups, proxyHosts    string
}

func (f *authFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&f.mode, "auth-mode", os.Getenv("SWARMWATCH_AUTH_MODE"), "API/UI authentication: none (single user; loopback or port-forward), token, oidc or proxy (env SWARMWATCH_AUTH_MODE; see docs/adr/0007-api-auth.md)")
	fs.BoolVar(&f.allowUnauth, "auth-allow-unauthenticated", os.Getenv("SWARMWATCH_AUTH_ALLOW_UNAUTHENTICATED") == "1", "allow -auth-mode none on a non-loopback -listen, when only a port-forward or a ClusterIP Service reaches it (env SWARMWATCH_AUTH_ALLOW_UNAUTHENTICATED=1)")
	fs.StringVar(&f.tokensDir, "auth-tokens-dir", os.Getenv("SWARMWATCH_AUTH_TOKENS_DIR"), "token mode: directory with one file per user or automation, content <role>:<token> (viewer, editor, admin); re-read every -auth-reload-interval. In proxy mode it adds bearer tokens for automation next to the proxy's identity headers (env SWARMWATCH_AUTH_TOKENS_DIR)")
	fs.DurationVar(&f.reload, "auth-reload-interval", 10*time.Second, "how often -auth-tokens-dir is re-read (a removed token stops working, with its sessions)")
	fs.DurationVar(&f.sessionTTL, "auth-session-ttl", 8*time.Hour, "browser session lifetime")
	fs.DurationVar(&f.sessionIdle, "auth-session-idle", time.Hour, "browser session idle timeout")
	fs.StringVar(&f.metricsTokenFile, "metrics-token-file", os.Getenv("SWARMWATCH_METRICS_TOKEN_FILE"), "file holding a bearer token that grants GET /metrics only, so Prometheus needs no user (env SWARMWATCH_METRICS_TOKEN_FILE)")
	fs.StringVar(&f.issuer, "auth-oidc-issuer", "", "oidc: issuer URL (https; discovery at /.well-known/openid-configuration)")
	fs.StringVar(&f.clientID, "auth-oidc-client-id", "", "oidc: client id")
	fs.StringVar(&f.clientSecretFile, "auth-oidc-client-secret-file", "", "oidc: file holding the client secret")
	fs.StringVar(&f.redirectURL, "auth-oidc-redirect-url", "", "oidc: this server's callback, https://<host>/auth/callback")
	fs.StringVar(&f.postLogout, "auth-oidc-post-logout-url", "", "oidc: where the provider sends the browser after logout (default: the redirect URL's origin)")
	fs.StringVar(&f.scopes, "auth-oidc-scopes", "openid,profile,email,groups", "oidc: scopes, comma-separated")
	fs.StringVar(&f.audiences, "auth-oidc-audiences", "", "oidc: audiences accepted on bearer JWTs, comma-separated (default: the client id)")
	fs.StringVar(&f.algs, "auth-oidc-algs", "RS256,ES256", "oidc: allowed ID-token signing algorithms (asymmetric only)")
	fs.StringVar(&f.rolesClaim, "auth-roles-claim", "groups", "oidc: claim holding groups or roles; a dotted path reaches nested claims (realm_access.roles)")
	fs.StringVar(&f.adminGroups, "auth-admin-groups", "", "oidc/proxy: groups granting admin, comma-separated")
	fs.StringVar(&f.editorGroups, "auth-editor-groups", "", "oidc/proxy: groups granting editor, comma-separated")
	fs.StringVar(&f.viewGroups, "auth-viewer-groups", "", "oidc/proxy: groups granting viewer, comma-separated")
	fs.StringVar(&f.defaultRole, "auth-default-role", "", "oidc/proxy: role when no group matches (empty denies)")
	fs.StringVar(&f.proxyCIDRs, "auth-proxy-cidrs", "", "proxy: addresses of the authenticating proxies (CIDRs, comma-separated); identity headers from anyone else are ignored. Also whose X-Forwarded-For is believed for login rate limits")
	fs.StringVar(&f.proxyHosts, "auth-proxy-hosts", os.Getenv("SWARMWATCH_AUTH_PROXY_HOSTS"), "proxy: Host names (host or host:port, comma-separated) on which identity headers are believed; required when -auth-proxy-cidrs covers loopback (a port-forward, sidecar or tailscale serve), so DNS-rebinding pages and requests that skip the proxy are refused (env SWARMWATCH_AUTH_PROXY_HOSTS)")
	fs.StringVar(&f.proxyUser, "auth-proxy-user-header", "X-Forwarded-User", "proxy: header carrying the user")
	fs.StringVar(&f.proxyGroups, "auth-proxy-groups-header", "X-Forwarded-Groups", "proxy: header carrying comma-separated groups")
}

// check runs before anything is opened: the listener rule and flag
// combinations that would be a silent backdoor.
func (f *authFlags) check(listenLoopback bool, apiToken string) (auth.Mode, error) {
	mode, err := auth.ParseMode(f.mode)
	if err != nil {
		return "", err
	}
	if err := auth.CheckListener(mode, listenLoopback, f.allowUnauth); err != nil {
		return "", err
	}
	if mode != auth.ModeNone && apiToken != "" {
		return "", errors.New("-api-token (SWARMWATCH_API_TOKEN) only applies to -auth-mode none; give automation its own token or JWT with a role instead")
	}
	return mode, nil
}

// actorKey derives the audit pseudonym key from the install salt.
func actorKey(salt string) []byte {
	m := hmac.New(sha256.New, []byte(salt))
	m.Write([]byte("swarmwatch audit actor v1"))
	return m.Sum(nil)
}

func (f *authFlags) build(mode auth.Mode, salt string, log *slog.Logger) (*auth.Authenticator, error) {
	cfg := auth.Config{Mode: mode, ActorKey: actorKey(salt), TokensDir: f.tokensDir, ReloadInterval: f.reload,
		SessionTTL: f.sessionTTL, SessionIdle: f.sessionIdle, Log: log,
		Proxy: auth.ProxyConfig{UserHeader: f.proxyUser, GroupsHeader: f.proxyGroups, Hosts: auth.SplitList(f.proxyHosts)}}
	if f.metricsTokenFile != "" {
		t, err := readTokenFile(f.metricsTokenFile)
		if err != nil {
			return nil, fmt.Errorf("metrics token: %w", err)
		}
		cfg.MetricsToken = t
	}
	var err error
	if cfg.TrustedProxies, err = auth.ParseCIDRs(f.proxyCIDRs); err != nil {
		return nil, fmt.Errorf("-auth-proxy-cidrs: %w", err)
	}
	def, err := auth.ParseRole(f.defaultRole)
	if err != nil {
		return nil, fmt.Errorf("-auth-default-role: %w", err)
	}
	cfg.Roles = auth.RoleMapping{Claim: f.rolesClaim, Admin: auth.SplitList(f.adminGroups),
		Editor: auth.SplitList(f.editorGroups), Viewer: auth.SplitList(f.viewGroups), Default: def}
	if mode == auth.ModeOIDC {
		secret := ""
		if f.clientSecretFile != "" {
			if secret, err = readTokenFile(f.clientSecretFile); err != nil {
				return nil, fmt.Errorf("oidc client secret: %w", err)
			}
		}
		cfg.OIDC = auth.OIDCConfig{Issuer: f.issuer, ClientID: f.clientID, ClientSecret: secret,
			RedirectURL: f.redirectURL, PostLogoutRedirectURL: f.postLogout, Scopes: auth.SplitList(f.scopes),
			Audiences: auth.SplitList(f.audiences), Algs: auth.SplitList(f.algs)}
	}
	return auth.New(cfg)
}
