package oauth

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/go-oauth2/oauth2/v4/models"
	"github.com/go-oauth2/oauth2/v4/store"
)

const (
	testPublicURL = "https://codeforge.test"
	testRedirect  = "https://oauth-redirect.googleusercontent.com/r/test-app"
	testClientID  = "gemini-test"
	testSecret    = "gemini-test-secret"
)

func testOAuthServer(t *testing.T) *Server {
	t.Helper()
	server, err := New(Config{
		PublicURL: testPublicURL, Password: "correct horse battery staple", StateDir: t.TempDir(),
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
		ClientID: testClientID, ClientSecret: testSecret, RedirectURI: testRedirect,
	})
	if err != nil {
		t.Fatal(err)
	}
	return server
}

func TestOAuthDiscoveryAndBearerChallenge(t *testing.T) {
	handler := testOAuthServer(t).Handler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	for _, path := range []string{"/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status = %d, body = %s", path, rec.Code, rec.Body.String())
		}
		var metadata map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &metadata); err != nil {
			t.Fatal(err)
		}
		if metadata["resource"] != testPublicURL+"/mcp" {
			t.Fatalf("unexpected resource metadata: %#v", metadata)
		}
	}
	req := httptest.NewRequest(http.MethodGet, "/.well-known/oauth-authorization-server", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"code_challenge_methods_supported":["S256"]`) || !strings.Contains(rec.Body.String(), `"token_endpoint_auth_methods_supported":["client_secret_basic","client_secret_post"]`) || strings.Contains(rec.Body.String(), `"client_id_metadata_document_supported":true`) {
		t.Fatalf("unexpected authorization metadata: status=%d body=%s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/mcp", nil)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	challenge := rec.Header().Get("WWW-Authenticate")
	if !strings.Contains(challenge, `resource_metadata="`+testPublicURL+`/.well-known/oauth-protected-resource/mcp"`) || !strings.Contains(challenge, requiredScope) {
		t.Fatalf("unexpected challenge: %q", challenge)
	}
}

func TestAuthorizeRejectsLegacyClientAndUnregisteredCallback(t *testing.T) {
	server := testOAuthServer(t)
	form := url.Values{"client_id": {"unregistered-client"}, "redirect_uri": {testRedirect}}
	if err := server.validateAuthorizationRequest(form); err == nil || !strings.Contains(err.Error(), "client_id") {
		t.Fatalf("expected legacy client rejection, got %v", err)
	}
	form.Set("client_id", testClientID)
	form.Set("redirect_uri", testRedirect+"-other")
	if err := server.validateAuthorizationRequest(form); err == nil || !strings.Contains(err.Error(), "redirect_uri") {
		t.Fatalf("expected exact callback matching, got %v", err)
	}
}

func TestLegacyOAuthStoreCannotAuthorizeGeminiRequests(t *testing.T) {
	stateDir := t.TempDir()
	legacy, err := store.NewFileTokenStore(filepath.Join(stateDir, "oauth.db"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	token := &models.Token{
		ClientID: "legacy-client",
		Scope:    requiredScope,
		Access:   "legacy-access", AccessCreateAt: now, AccessExpiresIn: time.Hour,
		Refresh: "legacy-refresh", RefreshCreateAt: now, RefreshExpiresIn: time.Hour,
		Extension: url.Values{"resource": {testPublicURL + "/mcp"}},
	}
	if err := legacy.Create(t.Context(), token); err != nil {
		t.Fatal(err)
	}
	server, err := New(Config{
		PublicURL: testPublicURL, Password: "password", StateDir: stateDir,
		ClientID: testClientID, ClientSecret: testSecret, RedirectURI: testRedirect,
	})
	if err != nil {
		t.Fatal(err)
	}
	handler := server.Handler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	req := httptest.NewRequest(http.MethodGet, "/mcp", nil)
	req.Header.Set("Authorization", "Bearer "+token.Access)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("legacy bearer token returned %d", rec.Code)
	}
	if status := tokenStatus(handler, url.Values{
		"grant_type": {"refresh_token"}, "refresh_token": {token.Refresh},
		"client_id": {testClientID}, "client_secret": {testSecret},
	}); status < 400 || status >= 500 {
		t.Fatalf("legacy refresh token returned %d", status)
	}
}

func TestAuthorizationCodePKCERefreshAndProtectedRequest(t *testing.T) {
	server := testOAuthServer(t)
	handler := server.Handler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	verifier := strings.Repeat("v", 64)
	digest := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(digest[:])
	form := url.Values{
		"response_type":         {"code"},
		"client_id":             {testClientID},
		"redirect_uri":          {testRedirect},
		"state":                 {"state-with-enough-entropy-1234567890"},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"password":              {"correct horse battery staple"},
	}
	req := httptest.NewRequest(http.MethodPost, "/oauth/authorize", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("Location") != "" {
		t.Fatalf("authorize status = %d, body = %s", rec.Code, rec.Body.String())
	}
	link := regexp.MustCompile(`<a href="([^"]+)">Return to Gemini</a>`).FindStringSubmatch(rec.Body.String())
	if len(link) != 2 {
		t.Fatal("authorization completion page did not link back to Gemini")
	}
	location, err := url.Parse(html.UnescapeString(link[1]))
	if err != nil {
		t.Fatal(err)
	}
	if location.Scheme+"://"+location.Host+location.Path != testRedirect ||
		location.Query().Get("state") != form.Get("state") || location.Query().Get("code") == "" {
		t.Fatalf("unexpected authorization redirect: %s", location)
	}

	exchange := url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {testClientID},
		"redirect_uri":  {testRedirect},
		"code":          {location.Query().Get("code")},
		"code_verifier": {verifier},
	}
	for _, secret := range []string{"", "wrong"} {
		exchange.Set("client_secret", secret)
		if status := tokenStatus(handler, exchange); status < 400 || status >= 500 {
			t.Fatalf("invalid client credentials returned %d", status)
		}
	}
	exchange.Set("client_secret", testSecret)
	exchange.Set("resource", testPublicURL+"/other")
	if status := tokenStatus(handler, exchange); status != http.StatusBadRequest {
		t.Fatalf("wrong resource returned %d", status)
	}
	exchange.Del("resource")
	tokens := exchangeToken(t, handler, exchange)
	access, _ := tokens["access_token"].(string)
	refresh, _ := tokens["refresh_token"].(string)
	if access == "" || refresh == "" {
		t.Fatalf("missing tokens: %#v", tokens)
	}

	req = httptest.NewRequest(http.MethodGet, "/mcp", nil)
	req.Header.Set("Authorization", "Bearer "+access)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("protected status = %d, body = %s", rec.Code, rec.Body.String())
	}

	refreshRequest := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refresh},
	}
	refreshed := exchangeToken(t, handler, refreshRequest)
	if refreshed["access_token"] == "" || refreshed["access_token"] == access || refreshed["refresh_token"] != refresh {
		t.Fatalf("expected new access token and stable refresh token: %#v", refreshed)
	}
	refreshedAccess, _ := refreshed["access_token"].(string)
	req = httptest.NewRequest(http.MethodGet, "/mcp", nil)
	req.Header.Set("Authorization", "Bearer "+refreshedAccess)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("refreshed access token status = %d, body = %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/mcp", nil)
	req.Header.Set("Authorization", "Bearer "+access)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("old access token remained valid after rotation: status=%d", rec.Code)
	}
	if again := exchangeToken(t, handler, refreshRequest); again["refresh_token"] != refresh {
		t.Fatal("Gemini could not reuse its original refresh token")
	}
}

func TestAuthorizeRejectsWrongPasswordAndNonS256PKCE(t *testing.T) {
	handler := testOAuthServer(t).Handler(http.NotFoundHandler())
	base := url.Values{
		"response_type": {"code"}, "client_id": {testClientID}, "redirect_uri": {testRedirect},
		"scope": {requiredScope}, "state": {"state-with-enough-entropy-1234567890"},
		"resource": {testPublicURL + "/mcp"}, "code_challenge": {strings.Repeat("x", 43)},
		"code_challenge_method": {"S256"}, "password": {"wrong"},
	}
	req := httptest.NewRequest(http.MethodPost, "/oauth/authorize", strings.NewReader(base.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "Invalid password") {
		t.Fatalf("wrong password status = %d, body = %s", rec.Code, rec.Body.String())
	}

	base.Set("password", "correct horse battery staple")
	base.Set("code_challenge_method", "plain")
	req = httptest.NewRequest(http.MethodPost, "/oauth/authorize", strings.NewReader(base.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("plain PKCE status = %d, body = %s", rec.Code, rec.Body.String())
	}
}

func TestLoginCSPKeepsPasswordFormSameOrigin(t *testing.T) {
	handler := testOAuthServer(t).Handler(http.NotFoundHandler())
	query := url.Values{
		"response_type": {"code"}, "client_id": {testClientID}, "redirect_uri": {testRedirect},
		"scope": {requiredScope}, "state": {"state-with-enough-entropy-1234567890"},
		"resource": {testPublicURL + "/mcp"}, "code_challenge": {strings.Repeat("x", 43)},
		"code_challenge_method": {"S256"},
	}
	req := httptest.NewRequest(http.MethodGet, "/oauth/authorize?"+query.Encode(), nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("login status = %d, body = %s", rec.Code, rec.Body.String())
	}
	csp := rec.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "form-action 'self';") || !strings.Contains(rec.Body.String(), `action="/oauth/authorize"`) {
		t.Fatalf("login must submit to CodeForge under the same-origin form policy: %q", csp)
	}
}

func exchangeToken(t *testing.T, handler http.Handler, form url.Values) map[string]any {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/oauth/token", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if !form.Has("client_id") {
		req.SetBasicAuth(testClientID, testSecret)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("token status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var result map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func tokenStatus(handler http.Handler, form url.Values) int {
	req := httptest.NewRequest(http.MethodPost, "/oauth/token", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec.Code
}
