package oauth

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

const (
	testPublicURL = "https://codeforge.test"
	testRedirect  = "https://chatgpt.com/connector/oauth/test-callback"
	testClientID  = "https://chatgpt.com/oauth/test/client.json"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return fn(req)
}

func metadataClient(t *testing.T, document string, requests *atomic.Int32) *http.Client {
	t.Helper()
	return &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.String() != testClientID {
			t.Fatalf("unexpected metadata URL: %s", req.URL)
		}
		if requests != nil {
			requests.Add(1)
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(strings.NewReader(document)),
			Request:    req,
		}, nil
	})}
}

func validMetadata() string {
	return `{"client_id":"` + testClientID + `","client_name":"ChatGPT","redirect_uris":["` + testRedirect + `"],"grant_types":["authorization_code","refresh_token"],"response_types":["code"],"token_endpoint_auth_methods_supported":["none","private_key_jwt"]}`
}

func testOAuthServer(t *testing.T) *Server {
	t.Helper()
	server, err := New(Config{
		PublicURL: testPublicURL, Password: "correct horse battery staple", StateDir: t.TempDir(),
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), MetadataClient: metadataClient(t, validMetadata(), nil),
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
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"code_challenge_methods_supported":["S256"]`) || !strings.Contains(rec.Body.String(), `"token_endpoint_auth_methods_supported":["none"]`) || !strings.Contains(rec.Body.String(), `"client_id_metadata_document_supported":true`) {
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

func TestCIMDRejectsUntrustedClientsAndRedirectsAndCachesMetadata(t *testing.T) {
	var requests atomic.Int32
	server, err := New(Config{
		PublicURL: testPublicURL, Password: "password", StateDir: t.TempDir(),
		MetadataClient: metadataClient(t, validMetadata(), &requests),
	})
	if err != nil {
		t.Fatal(err)
	}
	form := url.Values{"client_id": {testClientID}, "redirect_uri": {testRedirect}}
	if _, err := server.resolveClient(t.Context(), "https://example.com/client.json"); err == nil {
		t.Fatal("accepted a CIMD document outside chatgpt.com")
	}
	if err := server.validateAuthorizationRequest(t.Context(), form); err == nil || !strings.Contains(err.Error(), "response_type") {
		t.Fatalf("expected validation to continue after CIMD resolution, got %v", err)
	}
	if err := server.validateAuthorizationRequest(t.Context(), form); err == nil || !strings.Contains(err.Error(), "response_type") {
		t.Fatalf("expected cached validation, got %v", err)
	}
	if requests.Load() != 1 {
		t.Fatalf("metadata requests = %d, want 1", requests.Load())
	}
	form.Set("redirect_uri", "https://chatgpt.com/connector/oauth/attacker")
	if err := server.validateAuthorizationRequest(t.Context(), form); err == nil || !strings.Contains(err.Error(), "not registered") {
		t.Fatalf("accepted unregistered redirect URI: %v", err)
	}
}

func TestCIMDRejectsMismatchedMetadata(t *testing.T) {
	server, err := New(Config{
		PublicURL: testPublicURL, Password: "password", StateDir: t.TempDir(),
		MetadataClient: metadataClient(t, strings.Replace(validMetadata(), testClientID, "https://chatgpt.com/oauth/other/client.json", 1), nil),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := server.resolveClient(t.Context(), testClientID); err == nil || !strings.Contains(err.Error(), "mismatched") {
		t.Fatalf("accepted mismatched client metadata: %v", err)
	}
}

func TestCIMDAcceptsSingularTokenEndpointAuthMethod(t *testing.T) {
	document := strings.Replace(validMetadata(), `"token_endpoint_auth_methods_supported":["none","private_key_jwt"]`, `"token_endpoint_auth_method":"none"`, 1)
	server, err := New(Config{
		PublicURL: testPublicURL, Password: "password", StateDir: t.TempDir(),
		MetadataClient: metadataClient(t, document, nil),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := server.resolveClient(t.Context(), testClientID); err != nil {
		t.Fatalf("rejected singular token endpoint authentication method: %v", err)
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
		"scope":                 {requiredScope + " " + offlineAccessScope},
		"state":                 {"state-with-enough-entropy-1234567890"},
		"resource":              {testPublicURL + "/mcp"},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"password":              {"correct horse battery staple"},
	}
	req := httptest.NewRequest(http.MethodPost, "/oauth/authorize", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusFound {
		t.Fatalf("authorize status = %d, body = %s", rec.Code, rec.Body.String())
	}
	location, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	if location.Query().Get("state") != form.Get("state") || location.Query().Get("code") == "" {
		t.Fatalf("unexpected authorization redirect: %s", location)
	}

	tokens := exchangeToken(t, handler, url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {testClientID},
		"redirect_uri":  {testRedirect},
		"code":          {location.Query().Get("code")},
		"code_verifier": {verifier},
		"resource":      {testPublicURL + "/mcp"},
	})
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

	refreshed := exchangeToken(t, handler, url.Values{
		"grant_type":    {"refresh_token"},
		"client_id":     {testClientID},
		"refresh_token": {refresh},
		"resource":      {testPublicURL + "/mcp"},
	})
	if refreshed["access_token"] == "" || refreshed["refresh_token"] == "" || refreshed["refresh_token"] == refresh {
		t.Fatalf("refresh did not rotate tokens: %#v", refreshed)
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
	if status := tokenStatus(handler, url.Values{
		"grant_type": {"refresh_token"}, "client_id": {testClientID}, "refresh_token": {refresh}, "resource": {testPublicURL + "/mcp"},
	}); status == http.StatusOK {
		t.Fatal("old refresh token remained valid after rotation")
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

func TestLoginCSPAllowsChatGPTOAuthCallback(t *testing.T) {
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
	if !strings.Contains(csp, "form-action 'self' https://chatgpt.com") {
		t.Fatalf("CSP blocks OAuth callback: %q", csp)
	}
}

func exchangeToken(t *testing.T, handler http.Handler, form url.Values) map[string]any {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/oauth/token", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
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
