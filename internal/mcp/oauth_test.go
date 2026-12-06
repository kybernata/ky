package mcp

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kybernata/ky/application"
	"github.com/kybernata/ky/config"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"golang.org/x/oauth2"
)

type oauthWire struct {
	t                                                *testing.T
	mu                                               sync.Mutex
	failure                                          string
	registrations, exchanges, refreshes, revocations int
	challenge, redirect, state                       string
	resource                                         string
	applicationType                                  string
	noReplacement                                    bool
	afterRefresh                                     func()
}

func oauthResponse(status int, value any) *http.Response {
	data, _ := json.Marshal(value)
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader(data))}
}

func (w *oauthWire) RoundTrip(r *http.Request) (*http.Response, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if r.Header.Get("Authorization") != "" {
		w.t.Error("resource bearer leaked into discovery/registration/token/revocation")
	}
	if r.URL.String() == "https://resource.invalid/mcp" {
		resp := oauthResponse(401, nil)
		if w.failure != "path" && w.failure != "root" && w.failure != "oidc" {
			resp.Header.Set("WWW-Authenticate", `Bearer resource_metadata="https://resource.invalid/meta", scope="read:chosen"`)
		}
		return resp, nil
	}
	if r.URL.Host == "resource.invalid" {
		if w.failure == "path" && r.URL.Path == "/meta" || w.failure == "root" && r.URL.Path != "/.well-known/oauth-protected-resource" {
			return oauthResponse(404, nil), nil
		}
		if w.failure == "bad-prm" {
			return oauthResponse(200, map[string]any{"resource": "https://other.invalid"}), nil
		}
		resource := "https://resource.invalid/mcp"
		if w.failure == "root" {
			resource = "https://resource.invalid"
		}
		metadata := map[string]any{"resource": resource, "authorization_servers": []string{"https://issuer.invalid"}, "scopes_supported": []string{"read:minimum"}}
		if w.failure == "oversized" {
			metadata["resource_name"] = strings.Repeat("r", 600000)
		}
		return oauthResponse(200, metadata), nil
	}
	if r.URL.Host != "issuer.invalid" {
		w.t.Error("unexpected OAuth host")
		return nil, errors.New("wrong host")
	}
	if strings.Contains(r.URL.Path, ".well-known") {
		if w.failure == "oidc" && strings.Contains(r.URL.Path, "oauth-authorization-server") {
			return oauthResponse(404, nil), nil
		}
		if w.failure == "asm-denied" {
			return oauthResponse(401, nil), nil
		}
		issuer, pkce := "https://issuer.invalid", "S256"
		if w.failure == "issuer-slash" {
			issuer += "/"
		}
		if w.failure == "pkce" {
			pkce = "plain"
		}
		metadata := map[string]any{"issuer": issuer, "authorization_endpoint": "https://issuer.invalid/authorize", "token_endpoint": "https://issuer.invalid/token", "registration_endpoint": "https://issuer.invalid/register", "revocation_endpoint": "https://issuer.invalid/revoke", "code_challenge_methods_supported": []string{pkce}, "scopes_supported": []string{"offline_access"}, "authorization_response_iss_parameter_supported": w.failure == "iss"}
		if w.failure == "oversized" {
			metadata["service_documentation"] = "https://issuer.invalid/" + strings.Repeat("a", 600000)
		}
		return oauthResponse(200, metadata), nil
	}
	if r.URL.Path == "/register" {
		w.registrations++
		var meta oauthex.ClientRegistrationMetadata
		applicationType := w.applicationType
		if applicationType == "" {
			applicationType = "native"
		}
		if json.NewDecoder(r.Body).Decode(&meta) != nil || meta.TokenEndpointAuthMethod != "none" || meta.ApplicationType != applicationType || len(meta.RedirectURIs) != 1 {
			w.t.Error("incorrect callback DCR")
		}
		w.redirect = meta.RedirectURIs[0]
		return oauthResponse(201, &oauthex.ClientRegistrationResponse{ClientID: "client-context-A", ClientRegistrationMetadata: meta}), nil
	}
	if r.URL.Path == "/revoke" {
		w.revocations++
		if w.failure == "revoke" {
			return oauthResponse(500, nil), nil
		}
		return oauthResponse(200, nil), nil
	}
	if r.URL.Path != "/token" {
		return nil, errors.New("unexpected request")
	}
	if err := r.ParseForm(); err != nil {
		return nil, err
	}
	if r.Form.Get("resource") != w.resource || r.Form.Get("client_id") != "client-context-A" {
		w.t.Error("token exchange lost resource/client binding")
	}
	if r.Form.Get("grant_type") == "authorization_code" {
		w.exchanges++
		hash := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
		if base64.RawURLEncoding.EncodeToString(hash[:]) != w.challenge || r.Form.Get("redirect_uri") != w.redirect || r.Form.Get("code") != "one-use-code" {
			w.t.Error("PKCE/code/redirect not bound")
		}
		return oauthResponse(200, map[string]any{"access_token": "access-original", "refresh_token": "refresh-original", "token_type": "Bearer", "expires_in": 3600, "scope": "read:granted"}), nil
	}
	w.refreshes++
	if w.failure == "refresh" {
		return oauthResponse(400, map[string]string{"error": "invalid_grant", "error_description": "secret-must-not-appear"}), nil
	}
	if r.Form.Get("refresh_token") != "refresh-original" && r.Form.Get("refresh_token") != "refresh-rotated" {
		w.t.Error("incorrect refresh token")
	}
	result := map[string]any{"access_token": "access-refreshed", "token_type": "Bearer", "expires_in": 3600}
	if !w.noReplacement {
		result["refresh_token"] = "refresh-rotated"
	}
	if w.afterRefresh != nil {
		w.afterRefresh()
	}
	return oauthResponse(200, result), nil
}

func installOAuthWire(t *testing.T, wire *oauthWire) {
	t.Helper()
	original := http.DefaultTransport
	http.DefaultTransport = wire
	t.Cleanup(func() { http.DefaultTransport = original })
}

func oauthConfiguration(redirect string) config.MCPConfig {
	return config.MCPConfig{Enabled: true, Servers: map[string]config.ServerConfig{"linear-test": {Enabled: true, Connection: &config.Connection{Transport: "streamable_http", URL: "https://resource.invalid/mcp", Auth: &config.MCPAuth{Type: "oauth", Registration: &config.OAuthRegistration{Type: "dynamic", RedirectURI: redirect}}}}}}
}

func oauthTempDir(t *testing.T) string {
	t.Helper()
	// macOS's temporary root can itself be a symlink. Exercise a real private
	// directory without weakening the product's refusal of symlinked roots.
	path, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func TestOAuthDiscoveryValidation(t *testing.T) {
	for _, failure := range []string{"challenge", "path", "root", "oidc", "bad-prm", "asm-denied", "issuer-slash", "pkce"} {
		t.Run(failure, func(t *testing.T) {
			w := &oauthWire{t: t, failure: failure}
			installOAuthWire(t, w)
			c, scopes, err := discoverAuthorization(t.Context(), "https://resource.invalid/mcp")
			bad := failure == "bad-prm" || failure == "asm-denied" || failure == "issuer-slash" || failure == "pkce"
			if (err != nil) != bad {
				t.Fatalf("discovery error = %v, invalid=%v", err, bad)
			}
			if !bad {
				want := "read:minimum"
				if failure == "challenge" {
					want = "read:chosen"
				}
				if len(scopes) != 1 || scopes[0] != want || c.IssuerMeta.Issuer != "https://issuer.invalid" {
					t.Fatal("wrong discovered identity/scopes")
				}
			}
		})
	}
}

type authWriter struct {
	callback func(string)
	bytes.Buffer
}

func (w *authWriter) Write(p []byte) (int, error) {
	n, err := w.Buffer.Write(p)
	if strings.Contains(string(p), "Open this URL") {
		lines := strings.Split(strings.TrimSpace(string(p)), "\n")
		w.callback(lines[len(lines)-1])
	}
	return n, err
}

// The deliberate loopback exception: one selected callback port, reused for
// sequential consent attempts. Issuer/resource/token traffic is still injected.
// The callback browser uses the actual HTTP transport, as does an SSH forward's
// far end. KY_SKIP_LOOPBACK leaves the remaining suite socket-free.
func TestOAuthLoopbackLoginLifecycle(t *testing.T) {
	testOAuthLoginLifecycle(t, false)
}

func TestOAuthHTTPSLoginLifecycle(t *testing.T) {
	testOAuthLoginLifecycle(t, true)
}

func testOAuthLoginLifecycle(t *testing.T, secure bool) {
	t.Helper()
	if os.Getenv("KY_SKIP_LOOPBACK") == "1" {
		t.Skip("loopback explicitly disabled")
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	redirect := "http://" + listener.Addr().String() + "/oauth/callback"
	_ = listener.Close()
	t.Setenv("XDG_DATA_HOME", oauthTempDir(t))
	w := &oauthWire{t: t, resource: "https://resource.invalid/mcp"}
	actual := http.DefaultTransport
	installOAuthWire(t, w)
	cfg := oauthConfiguration(redirect)
	connection := cfg.Servers["linear-test"].Connection
	if secure {
		// A real TLS browser connection to a separately bound wildcard listener.
		// Only issuer/token traffic is injected. The synthetic CA is trusted by
		// this client alone; never disable certificate or hostname verification.
		public, private, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		template := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{"callback.invalid"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
		der, err := x509.CreateCertificate(rand.Reader, template, template, public, private)
		if err != nil {
			t.Fatal(err)
		}
		key, err := x509.MarshalPKCS8PrivateKey(private)
		if err != nil {
			t.Fatal(err)
		}
		registration := connection.Auth.Registration
		registration.TLSCertFile = filepath.Join(t.TempDir(), "certificate.pem")
		registration.TLSKeyFile = filepath.Join(t.TempDir(), "key.pem")
		if err := os.WriteFile(registration.TLSCertFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(registration.TLSKeyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}), 0o600); err != nil {
			t.Fatal(err)
		}
		_, port, _ := net.SplitHostPort(listener.Addr().String())
		redirect = "https://callback.invalid:" + port + "/oauth/callback"
		registration.RedirectURI, registration.ListenAddress = redirect, "0.0.0.0:"+port
		w.applicationType = "web"
		roots := x509.NewCertPool()
		certificate, _ := x509.ParseCertificate(der)
		roots.AddCert(certificate)
		transport := actual.(*http.Transport).Clone()
		transport.Proxy = nil
		transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}
		transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, "127.0.0.1:"+port)
		}
		t.Cleanup(transport.CloseIdleConnections)
		actual = transport
		for _, invalid := range []string{"missing-file", "wrong-host", "occupied-port"} {
			original := *registration
			var occupied net.Listener
			switch invalid {
			case "missing-file":
				registration.TLSKeyFile += ".missing"
			case "wrong-host":
				registration.RedirectURI = strings.Replace(redirect, "callback.invalid", "wrong.invalid", 1)
			case "occupied-port":
				occupied, err = net.Listen("tcp4", registration.ListenAddress)
				if err != nil {
					t.Fatal(err)
				}
			}
			loginErr := Operate(t.Context(), cfg, "ky", []string{"login", "linear-test"}, io.Discard)
			if occupied != nil {
				_ = occupied.Close()
			}
			*registration = original
			if loginErr == nil || w.registrations != 0 || w.exchanges != 0 {
				t.Fatalf("invalid TLS setup reached registration: %s", invalid)
			}
		}
	}
	store, _ := storeFor("ky", "linear-test", connection)
	browser := &http.Client{Transport: actual, Timeout: 5 * time.Second}
	output := &authWriter{callback: func(raw string) {
		authorize, _ := url.Parse(raw)
		q := authorize.Query()
		w.challenge, w.redirect, w.state = q.Get("code_challenge"), q.Get("redirect_uri"), q.Get("state")
		scopes := strings.Fields(q.Get("scope"))
		slices.Sort(scopes)
		if q.Get("code_challenge_method") != "S256" || q.Get("resource") != w.resource || !slices.Equal(scopes, []string{"offline_access", "read:chosen"}) {
			t.Error("wrong authorization parameters")
		}
		if secure {
			entry := *browser
			entry.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
			u, _ := url.Parse(redirect)
			u.Path = "/"
			resp, err := entry.Get(u.String())
			if err != nil {
				t.Fatal("HTTPS sign-in entry unreachable")
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != raw || resp.Header.Get("Cache-Control") != "no-store" {
				t.Fatal("HTTPS sign-in entry lost the original pending authorization")
			}
			for _, suffix := range []string{"?unrelated=1", "other"} {
				resp, err := entry.Get(u.String() + suffix)
				if err != nil {
					t.Fatal(err)
				}
				_ = resp.Body.Close()
				if resp.StatusCode != http.StatusBadRequest || resp.Header.Get("Location") != "" {
					t.Fatal("unexpected path/query exposed sign-in entry")
				}
			}
		}
		// Wrong state, path, issuer and duplicate fields must not consume login.
		for _, invalid := range []string{
			redirect + "?state=wrong&code=one-use-code",
			strings.Replace(redirect, "/oauth/callback", "/other", 1) + "?state=" + url.QueryEscape(w.state) + "&code=one-use-code",
			redirect + "?state=" + url.QueryEscape(w.state) + "&code=one-use-code&iss=https%3A%2F%2Fwrong.invalid",
			redirect + "?state=" + url.QueryEscape(w.state) + "&state=another&code=one-use-code",
			redirect + "?state=" + url.QueryEscape(w.state) + "&code=one-use-code&error=access_denied",
		} {
			resp, err := browser.Get(invalid)
			if err != nil {
				t.Error("callback request failed")
				continue
			}
			_ = resp.Body.Close()
			if resp.StatusCode != 400 {
				t.Error("uncorrelated callback consumed login")
			}
		}
		for _, method := range []string{http.MethodPost, http.MethodGet} {
			req, _ := http.NewRequest(method, redirect+"?state="+url.QueryEscape(w.state)+"&code=one-use-code", nil)
			if method == http.MethodGet {
				req.Host = "other.invalid"
			}
			resp, err := browser.Do(req)
			if err != nil {
				t.Error("negative callback method/host request failed")
				continue
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusBadRequest {
				t.Error("callback accepted incorrect method/host")
			}
		}
		resp, err := browser.Get(redirect + "?state=" + url.QueryEscape(w.state) + "&code=one-use-code&iss=https%3A%2F%2Fissuer.invalid")
		if err != nil {
			t.Error("valid callback failed")
			return
		}
		_ = resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Error("valid matching unadvertised issuer rejected")
		}
	}}
	if err := Operate(t.Context(), cfg, "ky", []string{"login", "linear-test"}, output); err != nil {
		t.Fatal(err)
	}
	c, err := store.read()
	if err != nil || c == nil || c.Token == nil || c.Token.AccessToken != "access-original" || len(c.Scopes) != 1 || c.Scopes[0] != "read:granted" || !c.ScopeKnown {
		t.Fatal("login not persisted with granted scopes")
	}
	if w.registrations != 1 || w.exchanges != 1 {
		t.Fatal("unexpected registration/exchange counts")
	}
	// Restart: independent store instance, same qualified context, no DCR/refresh.
	restarted, _ := storeFor("ky", "linear-test", connection)
	if tok, err := oauthCredential(t.Context(), restarted, c.Generation); err != nil || tok != "access-original" {
		t.Fatal("restart lost credentials")
	}
	// Two local contexts and changed connection identities do not inherit tokens.
	other, _ := storeFor("ky", "workspace-B", connection)
	if got, err := other.read(); err != nil || got != nil {
		t.Fatal("server contexts shared credentials")
	}
	for _, mutate := range []func(*config.Connection){func(c *config.Connection) { c.URL += "/changed" }, func(c *config.Connection) { c.Auth.Registration.RedirectURI += "/changed" }, func(c *config.Connection) {
		c.Auth.Registration.Type = "preregistered"
		c.Auth.Registration.ClientID = "different"
		c.Auth.Registration.Issuer = "https://other.invalid"
	}} {
		data, _ := json.Marshal(connection)
		var changed config.Connection
		_ = json.Unmarshal(data, &changed)
		mutate(&changed)
		s, _ := storeFor("ky", "linear-test", &changed)
		got, _ := s.read()
		if got != nil {
			t.Fatal("changed connection inherited credentials")
		}
	}
	// Serialize concurrent owners; rotated refresh token reaches disk before send.
	c.Token.Expiry = time.Now().Add(-time.Hour)
	if err := store.locked(t.Context(), func() error { return store.write(c) }); err != nil {
		t.Fatal(err)
	}
	var group sync.WaitGroup
	for range 4 {
		group.Go(func() {
			tok, err := oauthCredential(t.Context(), restarted, c.Generation)
			if err != nil || tok != "access-refreshed" {
				t.Error("concurrent refresh failed")
			}
		})
	}
	group.Wait()
	c, _ = store.read()
	if w.refreshes != 1 || c.Token.RefreshToken != "refresh-rotated" || c.Scopes[0] != "read:granted" || !c.ScopeKnown {
		t.Fatal("rotation not durable/serialized or scopes lost")
	}
	// A response without replacement preserves the most recently rotated token.
	w.noReplacement = true
	c.Token.Expiry = time.Now().Add(-time.Hour)
	_ = store.locked(t.Context(), func() error { return store.write(c) })
	if _, err := oauthCredential(t.Context(), store, c.Generation); err != nil {
		t.Fatal(err)
	}
	c, _ = store.read()
	if c.Token.RefreshToken != "refresh-rotated" {
		t.Fatal("missing replacement erased refresh token")
	}
	var status bytes.Buffer
	if err := Operate(t.Context(), cfg, "ky", []string{"status"}, &status); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(status.String(), `"offline":true`) || strings.Contains(status.String(), "access-") || strings.Contains(status.String(), "issuer.invalid") {
		t.Fatal("status leaked credentials or claims live state")
	}
	// Re-login reuses persisted DCR registration, not SDK's private memory cache.
	completeLogin := func(raw string) {
		u, _ := url.Parse(raw)
		w.challenge = u.Query().Get("code_challenge")
		w.redirect = u.Query().Get("redirect_uri")
		resp, err := browser.Get(redirect + "?state=" + url.QueryEscape(u.Query().Get("state")) + "&code=one-use-code")
		if err != nil {
			t.Error("relogin callback failed")
			return
		}
		_ = resp.Body.Close()
	}
	output.callback = completeLogin
	if err := Operate(t.Context(), cfg, "ky", []string{"login", "linear-test"}, output); err != nil {
		t.Fatal(err)
	}
	if w.registrations != 1 || w.exchanges != 2 {
		t.Fatal("DCR registration did not survive restart")
	}
	// Each discovery document is individually readable, but their combined
	// serialized credential is not. Failed replacement must preserve the grant.
	w.failure = "oversized"
	before, err := os.ReadFile(filepath.Join(store.directory, store.key+".json"))
	if err != nil {
		t.Fatal(err)
	}
	output.Reset()
	if err := Operate(t.Context(), cfg, "ky", []string{"login", "linear-test"}, output); err == nil || strings.Contains(output.String(), "credentials saved") {
		t.Fatal("oversized replacement claimed durable login success")
	}
	after, err := os.ReadFile(filepath.Join(store.directory, store.key+".json"))
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("oversized replacement lost prior credentials")
	}
	if tok, err := oauthCredential(t.Context(), restarted, c.Generation); err == nil || tok != "" {
		// The successful intervening login changed generation: this old owner
		// must still be invalidated, even though the oversized login failed.
		t.Fatal("old owner revived after failed replacement")
	}
	current, err := restarted.read()
	if err != nil || current == nil {
		t.Fatal("prior credential could not reopen")
	}
	if tok, err := oauthCredential(t.Context(), restarted, current.Generation); err != nil || tok != "access-original" {
		t.Fatal("failed replacement made prior grant unusable")
	}
	// First login rejects the same combined metadata before opening consent;
	// it must not leave a successful-looking but unreadable registration record.
	fresh, _ := storeFor("oversized-fixture", "linear-test", connection)
	if err := Operate(t.Context(), cfg, "oversized-fixture", []string{"login", "linear-test"}, io.Discard); err == nil {
		t.Fatal("oversized initial credential accepted")
	}
	if got, err := fresh.read(); err != nil || got != nil {
		t.Fatal("failed initial login left unreadable credentials")
	}
	w.failure = ""
	// The selected pre-registered public route must use the same SDK exchange
	// without DCR, and must reject a different configured issuer before consent.
	pre := oauthConfiguration(redirect)
	preRegistration := *connection.Auth.Registration
	preRegistration.Type, preRegistration.Issuer, preRegistration.ClientID = "preregistered", "https://wrong.invalid", "client-context-A"
	pre.Servers["linear-test"].Connection.Auth.Registration = &preRegistration
	if err := Operate(t.Context(), pre, "ky", []string{"login", "linear-test"}, output); err == nil {
		t.Fatal("pre-registered client accepted wrong issuer")
	}
	pre.Servers["linear-test"].Connection.Auth.Registration.Issuer = "https://issuer.invalid"
	if err := Operate(t.Context(), pre, "ky", []string{"login", "linear-test"}, output); err != nil {
		t.Fatal(err)
	}
	if w.registrations != 2 || w.exchanges != 4 {
		t.Fatal("pre-registered route registered or failed to exchange")
	}
	// Advertised iss is required even on error callbacks. Missing/wrong issuer
	// callbacks must not consume the pending request; a correlated denial does.
	w.failure = "iss"
	output.callback = func(raw string) {
		u, _ := url.Parse(raw)
		state := url.QueryEscape(u.Query().Get("state"))
		for _, suffix := range []string{"&code=one-use-code", "&error=access_denied&iss=https%3A%2F%2Fwrong.invalid"} {
			resp, err := browser.Get(redirect + "?state=" + state + suffix)
			if err != nil {
				t.Error("negative issuer callback failed")
				return
			}
			_ = resp.Body.Close()
			if resp.StatusCode != 400 {
				t.Error("missing or wrong advertised issuer accepted")
			}
		}
		resp, err := browser.Get(redirect + "?state=" + state + "&error=access_denied&error_description=secret-not-for-output&iss=https%3A%2F%2Fissuer.invalid")
		if err != nil {
			t.Error("correlated denial callback failed")
			return
		}
		_ = resp.Body.Close()
	}
	if err := Operate(t.Context(), cfg, "ky", []string{"login", "linear-test"}, output); err == nil || strings.Contains(err.Error(), "secret-not-for-output") {
		t.Fatal("error callback failed cancellation/redaction")
	}
	if w.exchanges != 4 {
		t.Fatal("denied consent exchanged a code")
	}
	ctx, cancel := context.WithCancel(t.Context())
	output.callback = func(string) { cancel() }
	if err := Operate(ctx, cfg, "ky", []string{"login", "linear-test"}, output); !errors.Is(err, context.Canceled) {
		t.Fatal("login did not honor cancellation")
	}
	if _, err := browser.Get(redirect); err == nil {
		t.Fatal("canceled callback listener remained open")
	}
	c, err = store.read()
	if err != nil || c == nil || c.Token == nil {
		t.Fatal("canceled login lost prior grant")
	}
	oldGeneration := c.Generation
	if err := Operate(t.Context(), cfg, "ky", []string{"logout", "linear-test"}, &status); err != nil {
		t.Fatal(err)
	}
	if _, err := oauthCredential(t.Context(), restarted, oldGeneration); !errors.Is(err, errAuthRequired) {
		t.Fatal("old owner survived logout")
	}
	if w.revocations != 2 {
		t.Fatal("selected refresh/access tokens not revoked")
	}
	if strings.Contains(status.String(), "access-original") || strings.Contains(status.String(), "refresh-original") {
		t.Fatal("logout leaked credentials")
	}
	for _, file := range []string{store.directory, filepath.Join(store.directory, store.key+".json"), filepath.Join(store.directory, store.key+".lock")} {
		info, err := os.Stat(file)
		if err != nil {
			t.Fatal(err)
		}
		want := os.FileMode(0o600)
		if info.IsDir() {
			want = 0o700
		}
		if info.Mode().Perm() != want {
			t.Fatal("unsafe credential permissions")
		}
	}
	// Recovery uses only the selected owned/private regular file, never the
	// malformed record's endpoints or tokens. Successful relogin must reopen.
	w.failure = ""
	output.callback = completeLogin
	for _, corrupt := range []string{"{", string(before) + "{}", string(before) + strings.Repeat(" ", 1<<20)} {
		path := filepath.Join(store.directory, store.key+".json")
		if err := os.WriteFile(path, []byte(corrupt), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := Operate(t.Context(), cfg, "ky", []string{"login", "linear-test"}, io.Discard); err == nil || !strings.Contains(err.Error(), "mcp logout") {
			t.Fatal("damaged record did not offer safe explicit recovery")
		}
		status.Reset()
		if err := Operate(t.Context(), cfg, "ky", []string{"logout", "linear-test"}, &status); err != nil {
			t.Fatal(err)
		}
		if w.revocations != 2 || !strings.Contains(status.String(), "provider grant may remain") {
			t.Fatal("damaged record trusted for revocation or false removal claim")
		}
		if _, err := oauthCredential(t.Context(), restarted, oldGeneration); !errors.Is(err, errAuthRequired) {
			t.Fatal("recovery revived old owner")
		}
		if err := Operate(t.Context(), cfg, "ky", []string{"login", "linear-test"}, output); err != nil {
			t.Fatal(err)
		}
		reopened, err := restarted.read()
		if err != nil || reopened == nil || reopened.Token == nil {
			t.Fatal("recovered login could not reopen")
		}
		if tok, err := oauthCredential(t.Context(), restarted, reopened.Generation); err != nil || tok != "access-original" {
			t.Fatal("recovered login unusable")
		}
	}
}

func TestOAuthExistingLoopbackCredentials(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", oauthTempDir(t))
	// This is the pre-HTTPS serialized connection identity. New optional fields
	// must not strand existing registrations or grants under a different key.
	legacy := `{"Namespace":"ky","Server":"linear-test","Connection":{"Transport":"streamable_http","Command":"","Args":null,"Env":null,"URL":"https://resource.invalid/mcp","Auth":{"Type":"oauth","Token":null,"Registration":{"Type":"dynamic","ClientID":"","Issuer":"","RedirectURI":"http://127.0.0.1:49151/callback"}}}}`
	hash := sha256.Sum256([]byte(legacy))
	key := fmt.Sprintf("%x", hash)
	directory := filepath.Join(os.Getenv("XDG_DATA_HOME"), "ky", "mcp-auth")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	record := fmt.Sprintf(`{"Version":1,"Binding":%q,"Generation":"legacy","Token":{"access_token":"fixture-only","token_type":"Bearer"},"Scopes":["read"],"ScopeKnown":true}`, key)
	if err := os.WriteFile(filepath.Join(directory, key+".json"), []byte(record), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := Operate(t.Context(), oauthConfiguration("http://127.0.0.1:49151/callback"), "ky", []string{"status", "linear-test"}, &out); err != nil || !strings.Contains(out.String(), `"credential_state":"cached"`) {
		t.Fatal("existing loopback grant no longer opens")
	}
}

func TestOAuthCredentialFailureAndLogout(t *testing.T) {
	for _, failure := range []string{"refresh", "missing-refresh", "pending", "storage-after-rotation", "revoke", "no-revoke"} {
		t.Run(failure, func(t *testing.T) {
			t.Setenv("XDG_DATA_HOME", oauthTempDir(t))
			w := &oauthWire{t: t, failure: failure, resource: "https://resource.invalid/mcp"}
			installOAuthWire(t, w)
			store, _ := storeFor("ky", "test", oauthConfiguration("http://127.0.0.1:49151/callback").Servers["linear-test"].Connection)
			c := newCredential()
			c.Resource = w.resource
			c.IssuerMeta = &oauthex.AuthServerMeta{Issuer: "https://issuer.invalid", TokenEndpoint: "https://issuer.invalid/token", RevocationEndpoint: "https://issuer.invalid/revoke"}
			c.Registration = &oauthex.ClientRegistrationResponse{ClientID: "client-context-A"}
			c.Token = &oauth2.Token{AccessToken: "expired", RefreshToken: "refresh-original", Expiry: time.Now().Add(-time.Hour)}
			if failure == "missing-refresh" {
				c.Token.RefreshToken = ""
			}
			if failure == "pending" {
				c.RefreshPending = true
			}
			if failure == "no-revoke" {
				c.IssuerMeta.RevocationEndpoint = ""
			}
			if err := store.locked(t.Context(), func() error { return store.write(c) }); err != nil {
				t.Fatal(err)
			}
			if failure == "storage-after-rotation" {
				path := filepath.Join(store.directory, store.key+".json")
				w.afterRefresh = func() {
					if err := os.Chmod(path, 0o644); err != nil {
						t.Error(err)
					}
				}
				if _, err := oauthCredential(t.Context(), store, c.Generation); err == nil {
					t.Fatal("returned non-durable rotated credential")
				}
				if err := os.Chmod(path, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if failure == "refresh" || failure == "missing-refresh" || failure == "pending" || failure == "storage-after-rotation" {
				for range 2 {
					if _, err := oauthCredential(t.Context(), store, c.Generation); err == nil || strings.Contains(err.Error(), "secret-must") {
						t.Fatal("failed refresh escaped recovery/redaction")
					}
				}
				want := 0
				if failure == "refresh" || failure == "storage-after-rotation" {
					want = 1
				}
				if w.refreshes != want {
					t.Fatal("uncertain/rejected refresh replayed")
				}
			} else {
				var out bytes.Buffer
				if err := logoutAuthorization(t.Context(), store, &out); err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(out.String(), "grant may remain") {
					t.Fatal("false remote revocation assurance")
				}
				got, _ := store.read()
				if got.Token != nil || got.Registration != nil {
					t.Fatal("logout retained secrets")
				}
			}
		})
	}
}

func TestOAuthPrivateStorageAndProcessLock(t *testing.T) {
	if os.Getenv("KY_AUTH_LOCK_CHILD") == "1" {
		store := &credentialStore{directory: os.Getenv("KY_AUTH_LOCK_DIRECTORY"), key: "fixture"}
		ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
		defer cancel()
		if !errors.Is(store.locked(ctx, func() error { return errors.New("must not acquire") }), context.DeadlineExceeded) {
			os.Exit(2)
		}
		return
	}
	root := oauthTempDir(t)
	store := &credentialStore{directory: filepath.Join(root, "private"), key: "fixture"}
	if err := store.locked(t.Context(), func() error {
		binary, err := os.Executable()
		if err != nil {
			return err
		}
		cmd := exec.Command(binary, "-test.run=^TestOAuthPrivateStorageAndProcessLock$")
		cmd.Env = append(os.Environ(), "KY_AUTH_LOCK_CHILD=1", "KY_AUTH_LOCK_DIRECTORY="+store.directory)
		if output, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("child lock check: %v %s", err, output)
		}
		return store.write(newCredential())
	}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(store.directory, "fixture.json")
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := store.read(); err == nil {
		t.Fatal("permissive credentials accepted")
	}
	if err := logoutAuthorization(t.Context(), store, io.Discard); err == nil {
		t.Fatal("logout recovery overwrote permissive credentials")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "target")
	if err := os.WriteFile(target, []byte("do-not-replace"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	if _, err := store.read(); err == nil {
		t.Fatal("symlink credential accepted")
	}
	if err := logoutAuthorization(t.Context(), store, io.Discard); err == nil {
		t.Fatal("logout recovery overwrote symlink credentials")
	}
	if err := store.locked(t.Context(), func() error { return store.write(newCredential()) }); err == nil {
		t.Fatal("symlink destination overwritten")
	}
	data, _ := os.ReadFile(target)
	if string(data) != "do-not-replace" {
		t.Fatal("symlink target changed")
	}
}

func TestOAuthToolRejectionNeverReposts(t *testing.T) {
	for _, status := range []int{200, 401, 403} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			t.Setenv("XDG_DATA_HOME", oauthTempDir(t))
			cfg := oauthConfiguration("http://127.0.0.1:49151/callback")
			connection := cfg.Servers["linear-test"].Connection
			store, _ := storeFor("ky", "linear-test", connection)
			c := newCredential()
			c.Resource = connection.URL
			c.Token = &oauth2.Token{AccessToken: "resource-secret", Expiry: time.Now().Add(time.Hour)}
			c.IssuerMeta = &oauthex.AuthServerMeta{Issuer: "https://issuer.invalid", TokenEndpoint: "https://issuer.invalid/token"}
			c.Registration = &oauthex.ClientRegistrationResponse{ClientID: "client-context-A"}
			if err := store.locked(t.Context(), func() error { return store.write(c) }); err != nil {
				t.Fatal(err)
			}
			posts := 0
			original := http.DefaultTransport
			http.DefaultTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.String() != connection.URL || r.Header.Get("Authorization") != "Bearer resource-secret" {
					t.Error("credential escaped qualified resource")
				}
				var req struct {
					ID     json.RawMessage `json:"id"`
					Method string          `json:"method"`
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					return nil, err
				}
				var result json.RawMessage
				switch req.Method {
				case "server/discover":
					result = json.RawMessage(`{"supportedVersions":["2026-07-28"],"capabilities":{"tools":{}}}`)
				case "tools/list":
					result = json.RawMessage(`{"tools":[{"name":"read","inputSchema":{"type":"object","properties":{"id":{"type":"integer","const":9007199254740993}}}}]}`)
				case "tools/call":
					posts++
					if status != 200 {
						resp := oauthResponse(status, map[string]string{"error": "secret-must-not-appear"})
						resp.Header.Set("WWW-Authenticate", `Bearer resource_metadata="https://unrelated.invalid/meta", error="insufficient_scope"`)
						return resp, nil
					}
					result = json.RawMessage(`{"content":[{"type":"text","text":"workspace-A account-specific fixture"}]}`)
				default:
					return nil, errors.New("unexpected auth or protocol operation")
				}
				return oauthResponse(200, struct {
					JSONRPC string          `json:"jsonrpc"`
					ID      json.RawMessage `json:"id"`
					Result  json.RawMessage `json:"result"`
				}{"2.0", req.ID, result}), nil
			})
			t.Cleanup(func() { http.DefaultTransport = original })
			// A missing neighboring grant must not remove this server's tools.
			cfg.Servers["auth-missing"] = cfg.Servers["linear-test"]
			var diagnostics bytes.Buffer
			tools, closeMCP := Connect(t.Context(), cfg, t.TempDir(), &diagnostics)
			defer closeMCP()
			if len(tools) != 1 || !strings.Contains(diagnostics.String(), "mcp login") || !bytes.Contains(tools[0].Parameters, []byte("9007199254740993")) {
				t.Fatal("auth isolation or exact schemas lost")
			}
			result, err := tools[0].Run(t.Context(), application.Call{Arguments: json.RawMessage(`{"id":9007199254740993}`)})
			if status == 200 && (err != nil || !strings.Contains(result, "workspace-A")) || status != 200 && (err == nil || strings.Contains(err.Error(), "secret-must")) {
				t.Fatal("auth tool outcome incorrect")
			}
			if posts != 1 {
				t.Fatal("authorization rejection replayed tools/call")
			}
			if err := logoutAuthorization(t.Context(), store, io.Discard); err != nil {
				t.Fatal(err)
			}
			if _, err := tools[0].Run(t.Context(), application.Call{Arguments: json.RawMessage(`{}`)}); err == nil || posts != 1 {
				t.Fatal("running owner sent after logout")
			}
		})
	}
}
