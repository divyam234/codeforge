package oauth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"time"

	gooauth "github.com/go-oauth2/oauth2/v4"
	gooautherrors "github.com/go-oauth2/oauth2/v4/errors"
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
	maxMetadataBytes   = 64 << 10
)

type Config struct {
	PublicURL      string
	Password       string
	StateDir       string
	Logger         *slog.Logger
	MetadataClient *http.Client
}

type clientMetadata struct {
	ClientID                 string          `json:"client_id"`
	ClientName               string          `json:"client_name"`
	RedirectURIs             []string        `json:"redirect_uris"`
	GrantTypes               []string        `json:"grant_types"`
	ResponseTypes            []string        `json:"response_types"`
	TokenEndpointAuthMethod  json.RawMessage `json:"token_endpoint_auth_method"`
	TokenEndpointAuthMethods []string        `json:"token_endpoint_auth_methods_supported"`
}

type cachedClient struct {
	metadata clientMetadata
	expires  time.Time
}

type Server struct {
	publicURL           string
	resourceURL         string
	password            string
	resourceMetadataURL string
	oauth               *gooauthserver.Server
	manager             *manage.Manager
	clients             *store.ClientStore
	metadataClient      *http.Client
	cacheMu             sync.Mutex
	clientCache         map[string]cachedClient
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
	metadataClient := cfg.MetadataClient
	if metadataClient == nil {
		metadataClient = &http.Client{
			Timeout: 5 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return errors.New("CIMD redirects are not allowed")
			},
		}
	}

	manager := manage.NewDefaultManager()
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
		IsRemoveRefreshing: true,
	})
	tokenStore, err := store.NewFileTokenStore(filepath.Join(cfg.StateDir, "oauth.db"))
	if err != nil {
		return nil, fmt.Errorf("open OAuth token store: %w", err)
	}
	manager.MapTokenStorage(tokenStore)
	clients := store.NewClientStore()
	manager.MapClientStorage(clients)
	resourceURL := publicURL + "/mcp"
	manager.SetExtractExtensionHandler(func(request *gooauth.TokenGenerateRequest, token gooauth.ExtendableTokenInfo) {
		if request.Request == nil {
			return
		}
		resource := request.Request.FormValue("resource")
		if resource != "" {
			token.SetExtension(url.Values{"resource": []string{resource}})
		}
	})

	serverConfig := gooauthserver.NewConfig()
	serverConfig.ForcePKCE = true
	serverConfig.AllowedResponseTypes = []gooauth.ResponseType{gooauth.Code}
	serverConfig.AllowedGrantTypes = []gooauth.GrantType{gooauth.AuthorizationCode, gooauth.Refreshing}
	serverConfig.AllowedCodeChallengeMethods = []gooauth.CodeChallengeMethod{gooauth.CodeChallengeS256}
	oauthServer := gooauthserver.NewServer(serverConfig, manager)
	oauthServer.SetClientInfoHandler(publicClientInfo)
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
		return "codeforge", nil
	})

	return &Server{
		publicURL:           publicURL,
		resourceURL:         resourceURL,
		password:            cfg.Password,
		resourceMetadataURL: publicURL + "/.well-known/oauth-protected-resource/mcp",
		oauth:               oauthServer,
		manager:             manager,
		clients:             clients,
		metadataClient:      metadataClient,
		clientCache:         make(map[string]cachedClient),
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
		"token_endpoint_auth_methods_supported": []string{"none"},
		"client_id_metadata_document_supported": true,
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
	if err := s.validateAuthorizationRequest(r.Context(), r.Form); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if r.Method == http.MethodGet {
		s.renderLogin(w, r.Form, "")
		return
	}
	providedHash := sha256.Sum256([]byte(r.FormValue("password")))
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
	if err := s.oauth.HandleAuthorizeRequest(w, r); err != nil {
		s.logger.WarnContext(r.Context(), "OAuth authorization failed", "error", err)
		http.Error(w, "authorization failed", http.StatusBadRequest)
	}
}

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
	if r.FormValue("resource") != s.resourceURL {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_target", "error_description": "resource must identify the CodeForge MCP endpoint"})
		return
	}
	metadata, err := s.resolveClient(r.Context(), r.FormValue("client_id"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_client", "error_description": err.Error()})
		return
	}
	registeredRedirect := metadata.RedirectURIs[0]
	if requestedRedirect := r.FormValue("redirect_uri"); requestedRedirect != "" {
		if !contains(metadata.RedirectURIs, requestedRedirect) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant", "error_description": "redirect_uri is not registered in the client metadata document"})
			return
		}
		registeredRedirect = requestedRedirect
	}
	if err := s.clients.Set(r.FormValue("client_id"), &models.Client{ID: r.FormValue("client_id"), Domain: registeredRedirect, Public: true}); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_client"})
		return
	}
	if err := s.oauth.HandleTokenRequest(w, r); err != nil {
		s.logger.WarnContext(r.Context(), "OAuth token request failed", "error", err)
	}
}

func (s *Server) verifyToken(ctx context.Context, raw string, _ *http.Request) (*mcpauth.TokenInfo, error) {
	token, err := s.manager.LoadAccessToken(ctx, raw)
	if err != nil || token == nil {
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
		UserID:     token.GetUserID(),
	}, nil
}

func (s *Server) validateAuthorizationRequest(ctx context.Context, form url.Values) error {
	metadata, err := s.resolveClient(ctx, form.Get("client_id"))
	if err != nil {
		return err
	}
	if !contains(metadata.RedirectURIs, form.Get("redirect_uri")) {
		return errors.New("redirect_uri is not registered in the client metadata document")
	}
	if err := s.clients.Set(form.Get("client_id"), &models.Client{ID: form.Get("client_id"), Domain: form.Get("redirect_uri"), Public: true}); err != nil {
		return errors.New("could not register OAuth client")
	}
	if form.Get("response_type") != "code" {
		return errors.New("response_type must be code")
	}
	if form.Get("resource") != s.resourceURL {
		return errors.New("resource must identify the CodeForge MCP endpoint")
	}
	if form.Get("code_challenge_method") != "S256" || strings.TrimSpace(form.Get("code_challenge")) == "" {
		return errors.New("PKCE with code_challenge_method=S256 is required")
	}
	if strings.TrimSpace(form.Get("state")) == "" {
		return errors.New("state is required")
	}
	if !validScopes(form.Get("scope")) {
		return errors.New("scope must include codeforge:tools and may include offline_access")
	}
	return nil
}

func (s *Server) resolveClient(ctx context.Context, clientID string) (clientMetadata, error) {
	parsed, err := url.Parse(clientID)
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() != "chatgpt.com" || parsed.Port() != "" || parsed.Path == "" || parsed.Path == "/" || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.User != nil {
		return clientMetadata{}, errors.New("client_id must be a valid https://chatgpt.com metadata document URL")
	}

	s.cacheMu.Lock()
	if cached, ok := s.clientCache[clientID]; ok && time.Now().Before(cached.expires) {
		s.cacheMu.Unlock()
		return cached.metadata, nil
	}
	s.cacheMu.Unlock()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, clientID, nil)
	if err != nil {
		return clientMetadata{}, errors.New("invalid client metadata request")
	}
	req.Header.Set("Accept", "application/json")
	resp, err := s.metadataClient.Do(req)
	if err != nil {
		return clientMetadata{}, errors.New("could not fetch client metadata document")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return clientMetadata{}, errors.New("client metadata document returned a non-200 response")
	}
	contentType := strings.ToLower(resp.Header.Get("Content-Type"))
	if !strings.Contains(contentType, "application/json") && !strings.Contains(contentType, "+json") {
		return clientMetadata{}, errors.New("client metadata document must be JSON")
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxMetadataBytes+1))
	if err != nil || len(body) > maxMetadataBytes {
		return clientMetadata{}, errors.New("client metadata document is too large or unreadable")
	}
	var metadata clientMetadata
	if err := json.Unmarshal(body, &metadata); err != nil {
		return clientMetadata{}, errors.New("client metadata document contains invalid JSON")
	}
	if err := validateClientMetadata(clientID, metadata); err != nil {
		return clientMetadata{}, err
	}
	if err := s.clients.Set(clientID, &models.Client{ID: clientID, Domain: metadata.RedirectURIs[0], Public: true}); err != nil {
		return clientMetadata{}, errors.New("could not register OAuth client")
	}

	s.cacheMu.Lock()
	if len(s.clientCache) >= 64 {
		clear(s.clientCache)
	}
	s.clientCache[clientID] = cachedClient{metadata: metadata, expires: time.Now().Add(5 * time.Minute)}
	s.cacheMu.Unlock()
	return metadata, nil
}

func validateClientMetadata(clientID string, metadata clientMetadata) error {
	if metadata.ClientID != clientID || strings.TrimSpace(metadata.ClientName) == "" || len(metadata.RedirectURIs) == 0 {
		return errors.New("client metadata document is missing required fields or has a mismatched client_id")
	}
	if !contains(metadata.GrantTypes, "authorization_code") || !contains(metadata.ResponseTypes, "code") {
		return errors.New("client metadata document does not support the authorization code flow")
	}
	authMethods := metadata.TokenEndpointAuthMethods
	if len(metadata.TokenEndpointAuthMethod) > 0 {
		var methods []string
		if err := json.Unmarshal(metadata.TokenEndpointAuthMethod, &methods); err != nil {
			var method string
			if err := json.Unmarshal(metadata.TokenEndpointAuthMethod, &method); err != nil {
				return errors.New("client metadata document has an invalid token endpoint authentication method")
			}
			methods = []string{method}
		}
		authMethods = append(authMethods, methods...)
	}
	if !contains(authMethods, "none") {
		return errors.New("client metadata document must support public token exchange")
	}
	for _, redirectURI := range metadata.RedirectURIs {
		parsed, err := url.Parse(redirectURI)
		if err != nil || parsed.Scheme != "https" || parsed.Hostname() != "chatgpt.com" || parsed.Port() != "" || parsed.Path == "" || parsed.Fragment != "" || parsed.User != nil {
			return errors.New("client metadata document contains an invalid redirect URI")
		}
	}
	return nil
}

func contains(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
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
</style></head><body><main><h1>CodeForge</h1><p>Enter the CodeForge API key to authorize ChatGPT.</p>{{if .Message}}<p class="error" role="alert">{{.Message}}</p>{{end}}
<form method="post">{{range .Fields}}<input type="hidden" name="{{.Name}}" value="{{.Value}}">{{end}}<label for="password">API key</label><input id="password" name="password" type="password" required autocomplete="current-password" autofocus><button type="submit">Authorize</button></form></main></body></html>`))

func publicClientInfo(r *http.Request) (string, string, error) {
	clientID := r.FormValue("client_id")
	if clientID == "" {
		return "", "", gooautherrors.ErrInvalidClient
	}
	return clientID, "", nil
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
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self' https://chatgpt.com; frame-ancestors 'none'")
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
