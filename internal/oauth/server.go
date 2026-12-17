package oauth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	gooauth "github.com/go-oauth2/oauth2/v4"
	gooautherrors "github.com/go-oauth2/oauth2/v4/errors"
	"github.com/go-oauth2/oauth2/v4/generates"
	"github.com/go-oauth2/oauth2/v4/manage"
	"github.com/go-oauth2/oauth2/v4/models"
	gooauthserver "github.com/go-oauth2/oauth2/v4/server"
	"github.com/go-oauth2/oauth2/v4/store"
	mcpauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
)

const (
	requiredScope      = "codeforge:tools"
	offlineAccessScope = "offline_access"
	geminiPrincipal    = "codeforge-gemini"
)

type Config struct {
	PublicURL    string
	Password     string
	StateDir     string
	Logger       *slog.Logger
	ClientID     string
	ClientSecret string
	RedirectURI  string
}

type persistentRefreshGenerator struct {
	gooauth.AccessGenerate
}

func (g persistentRefreshGenerator) Token(ctx context.Context, data *gooauth.GenerateBasic, generateRefresh bool) (string, string, error) {
	if refresh := data.TokenInfo.GetRefresh(); refresh != "" {
		access, _, err := g.AccessGenerate.Token(ctx, data, false)
		return access, refresh, err
	}
	return g.AccessGenerate.Token(ctx, data, generateRefresh)
}

type Server struct {
	publicURL           string
	resourceURL         string
	password            string
	resourceMetadataURL string
	oauth               *gooauthserver.Server
	manager             *manage.Manager
	clientID            string
	redirectURI         string
	logger              *slog.Logger
}

func New(cfg Config) (*Server, error) {
	publicURL := strings.TrimRight(strings.TrimSpace(cfg.PublicURL), "/")
	if publicURL == "" {
		return nil, errors.New("OAuth public URL is required")
	}
	parsedPublicURL, err := url.Parse(publicURL)
	if err != nil || parsedPublicURL.Host == "" || (parsedPublicURL.Scheme != "https" && parsedPublicURL.Hostname() != "localhost" && parsedPublicURL.Hostname() != "127.0.0.1") {
		return nil, errors.New("OAuth public URL must be an absolute HTTPS URL (HTTP is allowed only for localhost)")
	}
	if strings.TrimSpace(cfg.Password) == "" {
		return nil, errors.New("CODEFORGE_API_KEY is required as the OAuth login password")
	}
	if strings.TrimSpace(cfg.StateDir) == "" {
		return nil, errors.New("OAuth state directory is required")
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	if cfg.ClientID == "" || cfg.ClientSecret == "" {
		return nil, errors.New("CODEFORGE_GEMINI_CLIENT_ID and CODEFORGE_GEMINI_CLIENT_SECRET are required")
	}
	if cfg.ClientSecret == cfg.Password {
		return nil, errors.New("CODEFORGE_GEMINI_CLIENT_SECRET must differ from CODEFORGE_API_KEY")
	}
	redirect, err := url.Parse(cfg.RedirectURI)
	if err != nil || redirect.Scheme != "https" || redirect.User != nil || redirect.Fragment != "" ||
		redirect.RawQuery != "" || redirect.ForceQuery || !validGeminiRedirect(redirect) {
		return nil, errors.New("CODEFORGE_GEMINI_REDIRECT_URI must be the exact Google Connected Apps HTTPS callback")
	}

	manager := manage.NewDefaultManager()
	manager.MapAccessGenerate(persistentRefreshGenerator{generates.NewAccessGenerate()})
	manager.SetValidateURIHandler(func(registered, requested string) error {
		if registered != requested {
			return gooautherrors.ErrInvalidRedirectURI
		}
		return nil
	})
	manager.SetAuthorizeCodeTokenCfg(&manage.Config{
		AccessTokenExp:    time.Hour,
		RefreshTokenExp:   30 * 24 * time.Hour,
		IsGenerateRefresh: true,
	})
	manager.SetRefreshTokenCfg(&manage.RefreshingConfig{
		AccessTokenExp:     time.Hour,
		RefreshTokenExp:    30 * 24 * time.Hour,
		IsGenerateRefresh:  true,
		IsResetRefreshTime: true,
		IsRemoveAccess:     true,
	})
	// Use a separate store so pre-cutover codes and tokens cannot be exchanged.
	tokenStore, err := store.NewFileTokenStore(filepath.Join(cfg.StateDir, "oauth-gemini.db"))
	if err != nil {
		return nil, fmt.Errorf("open OAuth token store: %w", err)
	}
	manager.MapTokenStorage(tokenStore)
	clients := store.NewClientStore()
	if err := clients.Set(cfg.ClientID, &models.Client{ID: cfg.ClientID, Secret: cfg.ClientSecret, Domain: cfg.RedirectURI}); err != nil {
		return nil, fmt.Errorf("register Gemini OAuth client: %w", err)
	}
	manager.MapClientStorage(clients)
	resourceURL := publicURL + "/mcp"
	manager.SetExtractExtensionHandler(func(request *gooauth.TokenGenerateRequest, token gooauth.ExtendableTokenInfo) {
		if request.Request == nil {
			return
		}
		token.SetExtension(url.Values{"resource": {resourceURL}})
	})

	serverConfig := gooauthserver.NewConfig()
	serverConfig.ForcePKCE = true
	serverConfig.AllowedResponseTypes = []gooauth.ResponseType{gooauth.Code}
	serverConfig.AllowedGrantTypes = []gooauth.GrantType{gooauth.AuthorizationCode, gooauth.Refreshing}
	serverConfig.AllowedCodeChallengeMethods = []gooauth.CodeChallengeMethod{gooauth.CodeChallengeS256}
	oauthServer := gooauthserver.NewServer(serverConfig, manager)
	oauthServer.SetClientInfoHandler(func(r *http.Request) (string, string, error) {
		id, secret, err := clientCredentials(r)
		expected := sha256.Sum256([]byte(cfg.ClientSecret))
		provided := sha256.Sum256([]byte(secret))
		if err != nil || id != cfg.ClientID || subtle.ConstantTimeCompare(provided[:], expected[:]) != 1 {
			return "", "", gooautherrors.ErrInvalidClient
		}
		return id, secret, nil
	})
	oauthServer.SetRefreshingValidationHandler(func(token gooauth.TokenInfo) (bool, error) {
		return token.GetClientID() == cfg.ClientID, nil
	})
	oauthServer.SetAuthorizeScopeHandler(func(_ http.ResponseWriter, r *http.Request) (string, error) {
		scope := strings.Join(strings.Fields(r.FormValue("scope")), " ")
		if !validScopes(scope) {
			return "", gooautherrors.ErrInvalidScope
		}
		return scope, nil
	})
	oauthServer.SetClientScopeHandler(func(request *gooauth.TokenGenerateRequest) (bool, error) {
		return validScopes(request.Scope), nil
	})
	oauthServer.SetRefreshingScopeHandler(func(request *gooauth.TokenGenerateRequest, oldScope string) (bool, error) {
		if request.Scope == "" {
			return true, nil
		}
		return validScopes(request.Scope) && scopeSubset(request.Scope, oldScope), nil
	})
	oauthServer.SetUserAuthorizationHandler(func(http.ResponseWriter, *http.Request) (string, error) {
		return geminiPrincipal, nil
	})

	return &Server{
		publicURL:           publicURL,
		resourceURL:         resourceURL,
		password:            cfg.Password,
		resourceMetadataURL: publicURL + "/.well-known/oauth-protected-resource/mcp",
		oauth:               oauthServer,
		manager:             manager,
		clientID:            cfg.ClientID,
		redirectURI:         cfg.RedirectURI,
		logger:              logger,
	}, nil
}

func (s *Server) Handler(protected http.Handler) http.Handler {
	metadata := &oauthex.ProtectedResourceMetadata{
		Resource:             s.resourceURL,
		AuthorizationServers: []string{s.publicURL},
		ScopesSupported:      []string{requiredScope, offlineAccessScope},
	}
	mux := http.NewServeMux()
	metadataHandler := mcpauth.ProtectedResourceMetadataHandler(metadata)
	mux.Handle("/.well-known/oauth-protected-resource", metadataHandler)
	mux.Handle("/.well-known/oauth-protected-resource/mcp", metadataHandler)
	mux.HandleFunc("/.well-known/oauth-authorization-server", s.handleAuthorizationMetadata)
	mux.HandleFunc("/oauth/authorize", s.handleAuthorize)
	mux.HandleFunc("/oauth/token", s.handleToken)

	verify := mcpauth.RequireBearerToken(s.verifyToken, &mcpauth.RequireBearerTokenOptions{
		ResourceMetadataURL: s.resourceMetadataURL,
		Scopes:              []string{requiredScope},
	})
	mux.Handle("/", verify(protected))
	return securityHeaders(mux)
}

func (s *Server) handleAuthorizationMetadata(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"issuer":                                s.publicURL,
		"authorization_endpoint":                s.publicURL + "/oauth/authorize",
		"token_endpoint":                        s.publicURL + "/oauth/token",
		"response_types_supported":              []string{"code"},
		"grant_types_supported":                 []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":      []string{"S256"},
		"token_endpoint_auth_methods_supported": []string{"client_secret_basic", "client_secret_post"},
		"scopes_supported":                      []string{requiredScope, offlineAccessScope},
	})
}

func (s *Server) handleAuthorize(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid authorization request", http.StatusBadRequest)
		return
	}
	if err := s.validateAuthorizationRequest(r.Form); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if r.Method == http.MethodGet {
		s.renderLogin(w, r.Form, "")
		return
	}
	providedHash := sha256.Sum256([]byte(r.PostForm.Get("password")))
	expectedHash := sha256.Sum256([]byte(s.password))
	if subtle.ConstantTimeCompare(providedHash[:], expectedHash[:]) != 1 {
		s.logger.WarnContext(r.Context(), "OAuth login rejected", "remote_addr", r.RemoteAddr)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusUnauthorized)
		s.renderLogin(w, r.Form, "Invalid password.")
		return
	}
	r.Form.Del("password")
	r.PostForm.Del("password")
	if err := s.oauth.HandleAuthorizeRequest(authorizationNavigation{w}, r); err != nil {
		s.logger.WarnContext(r.Context(), "OAuth authorization failed", "error", err)
		http.Error(w, "authorization failed", http.StatusBadRequest)
	}
}

// End the form submission on CodeForge so the browser's form-action policy
// does not apply to Google's callback or its subsequent redirects.
type authorizationNavigation struct{ http.ResponseWriter }

func (w authorizationNavigation) WriteHeader(status int) {
	location := w.Header().Get("Location")
	if status != http.StatusFound || location == "" {
		w.ResponseWriter.WriteHeader(status)
		return
	}
	w.Header().Del("Location")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = authorizationCompleteTemplate.Execute(w.ResponseWriter, location)
}

var authorizationCompleteTemplate = template.Must(template.New("authorization-complete").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>Return to Gemini</title>
<meta http-equiv="refresh" content="0;url={{.}}"></head>
<body><p><a href="{{.}}">Return to Gemini</a></p></body></html>`))

func (s *Server) handleToken(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if err := r.ParseForm(); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}
	if resource := r.FormValue("resource"); resource != "" && resource != s.resourceURL {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_target", "error_description": "resource must identify the CodeForge MCP endpoint"})
		return
	}
	if r.FormValue("grant_type") == "authorization_code" && r.FormValue("redirect_uri") != s.redirectURI {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant", "error_description": "redirect_uri must match the configured Gemini callback"})
		return
	}
	if err := s.oauth.HandleTokenRequest(w, r); err != nil {
		s.logger.WarnContext(r.Context(), "OAuth token request failed", "error", err)
	}
}

func (s *Server) verifyToken(ctx context.Context, raw string, _ *http.Request) (*mcpauth.TokenInfo, error) {
	token, err := s.manager.LoadAccessToken(ctx, raw)
	if err != nil || token == nil || token.GetClientID() != s.clientID {
		return nil, mcpauth.ErrInvalidToken
	}
	extended, ok := token.(gooauth.ExtendableTokenInfo)
	if !ok || extended.GetExtension().Get("resource") != s.resourceURL {
		return nil, mcpauth.ErrInvalidToken
	}
	// s.logger.InfoContext(ctx, "OAuth token verified",
	// 	"scope", token.GetScope(),
	// 	"resource", extended.GetExtension().Get("resource"),
	// )
	return &mcpauth.TokenInfo{
		Scopes:     strings.Fields(token.GetScope()),
		Expiration: token.GetAccessCreateAt().Add(token.GetAccessExpiresIn()),
		UserID:     geminiPrincipal,
	}, nil
}

func (s *Server) validateAuthorizationRequest(form url.Values) error {
	if form.Get("client_id") != s.clientID {
		return errors.New("client_id is not registered")
	}
	if form.Get("redirect_uri") != s.redirectURI {
		return errors.New("redirect_uri must match the configured Gemini callback")
	}
	if form.Get("response_type") != "code" {
		return errors.New("response_type must be code")
	}
	if resource := form.Get("resource"); resource != "" && resource != s.resourceURL {
		return errors.New("resource must identify the CodeForge MCP endpoint")
	}
	if form.Get("code_challenge_method") != "S256" || strings.TrimSpace(form.Get("code_challenge")) == "" {
		return errors.New("PKCE with code_challenge_method=S256 is required")
	}
	if strings.TrimSpace(form.Get("state")) == "" {
		return errors.New("state is required")
	}
	if form.Get("scope") == "" {
		form.Set("scope", requiredScope)
	}
	if !validScopes(form.Get("scope")) {
		return errors.New("scope must include codeforge:tools and may include offline_access")
	}
	return nil
}

func validGeminiRedirect(redirect *url.URL) bool {
	switch redirect.Host {
	case "oauth-redirect.googleusercontent.com", "oauth-redirect-sandbox.googleusercontent.com", "oauth-redirect-test.googleusercontent.com":
		path := strings.Split(redirect.Path, "/")
		return len(path) == 3 && (path[1] == "r" || path[1] == "a") && path[2] != "" && path[2] != "." && path[2] != ".."
	default:
		return false
	}
}

func (s *Server) renderLogin(w http.ResponseWriter, form url.Values, message string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fields := make([]loginField, 0, len(form))
	for key, values := range form {
		if key == "password" {
			continue
		}
		for _, value := range values {
			fields = append(fields, loginField{Name: key, Value: value})
		}
	}
	_ = loginTemplate.Execute(w, struct {
		Fields  []loginField
		Message string
	}{Fields: fields, Message: message})
}

type loginField struct {
	Name  string
	Value string
}

var loginTemplate = template.Must(template.New("login").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Sign in to CodeForge</title><style>
body{font:16px/1.5 system-ui,sans-serif;background:#111827;color:#f9fafb;display:grid;min-height:100vh;place-items:center;margin:0}
main{width:min(28rem,calc(100% - 2rem));background:#1f2937;padding:2rem;border:1px solid #374151;border-radius:12px;box-sizing:border-box}
label,input,button{display:block;width:100%;box-sizing:border-box}input,button{font:inherit;padding:.75rem;border-radius:7px}input{margin:.5rem 0 1rem;border:1px solid #6b7280;background:#111827;color:#fff}button{border:0;background:#60a5fa;color:#0b1220;font-weight:700;cursor:pointer}.error{color:#fca5a5}
</style></head><body><main><h1>CodeForge</h1><p>Enter the CodeForge API key to authorize Gemini.</p>{{if .Message}}<p class="error" role="alert">{{.Message}}</p>{{end}}
<form method="post" action="/oauth/authorize">{{range .Fields}}<input type="hidden" name="{{.Name}}" value="{{.Value}}">{{end}}<label for="password">API key</label><input id="password" name="password" type="password" required autocomplete="current-password" autofocus><button type="submit">Authorize</button></form></main></body></html>`))

func clientCredentials(r *http.Request) (string, string, error) {
	if r.Header.Get("Authorization") == "" {
		return r.PostForm.Get("client_id"), r.PostForm.Get("client_secret"), nil
	}
	id, secret, ok := r.BasicAuth()
	if !ok || r.Form.Has("client_id") || r.Form.Has("client_secret") {
		return "", "", gooautherrors.ErrInvalidClient
	}
	id, err := url.QueryUnescape(id)
	if err != nil {
		return "", "", gooautherrors.ErrInvalidClient
	}
	secret, err = url.QueryUnescape(secret)
	return id, secret, err
}

func validScopes(scope string) bool {
	fields := strings.Fields(scope)
	if len(fields) == 0 {
		return false
	}
	foundRequired := false
	for _, field := range fields {
		switch field {
		case requiredScope:
			foundRequired = true
		case offlineAccessScope:
		default:
			return false
		}
	}
	return foundRequired
}

func scopeSubset(requested, granted string) bool {
	allowed := make(map[string]bool)
	for _, scope := range strings.Fields(granted) {
		allowed[scope] = true
	}
	for _, scope := range strings.Fields(requested) {
		if !allowed[scope] {
			return false
		}
	}
	return true
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
