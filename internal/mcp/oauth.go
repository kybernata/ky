package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/kybernata/ky/config"
	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"golang.org/x/oauth2"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func authClient() *http.Client {
	return &http.Client{Timeout: 30 * time.Second, Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if !secureAuthURL(r.URL.String()) {
			return nil, errors.New("OAuth requires secure endpoint")
		}
		return http.DefaultTransport.RoundTrip(r)
	}), CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func secureAuthURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Hostname() != "" && u.User == nil && !strings.Contains(raw, "#") && (u.Scheme == "https" || u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost" || u.Hostname() == "::1"))
}

// Use SDK discovery and validation but do not take its legacy synthetic-issuer
// fallback after invalid/missing metadata. Only 404 means try the next location.
func discoverAuthorization(ctx context.Context, endpoint string) (*credential, []string, error) {
	client := authClient()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, nil, errors.New("invalid OAuth endpoint")
	}
	response, err := client.Do(req)
	if err != nil {
		return nil, nil, errors.New("OAuth challenge unavailable")
	}
	_ = response.Body.Close()
	challenges, err := oauthex.ParseWWWAuthenticate(response.Header.Values("WWW-Authenticate"))
	if err != nil {
		return nil, nil, errors.New("invalid OAuth challenge")
	}
	var metadata string
	var scopes []string
	for _, c := range challenges {
		if strings.EqualFold(c.Scheme, "bearer") {
			metadata = c.Params["resource_metadata"]
			scopes = strings.Fields(c.Params["scope"])
			break
		}
	}
	u, _ := url.Parse(endpoint)
	base := *u
	base.RawQuery, base.ForceQuery, base.RawPath = "", false, ""
	base.Path = ""
	origin := base.String()
	base.Path = "/.well-known/oauth-protected-resource" + u.Path
	locations := []struct{ metadata, resource string }{}
	if metadata != "" {
		locations = append(locations, struct{ metadata, resource string }{metadata, endpoint})
	}
	locations = append(locations, struct{ metadata, resource string }{base.String(), endpoint})
	base.Path = "/.well-known/oauth-protected-resource"
	locations = append(locations, struct{ metadata, resource string }{base.String(), origin})
	// SDK PRM errors do not expose status types. Observe only status, never bodies
	// or credentials, to distinguish absent metadata from invalid metadata.
	baseTransport := client.Transport
	status := 0
	client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		resp, err := baseTransport.RoundTrip(r)
		if resp != nil {
			status = resp.StatusCode
		}
		return resp, err
	})
	c := newCredential()
	for _, location := range locations {
		status = 0
		prm, err := oauthex.GetProtectedResourceMetadata(ctx, location.metadata, location.resource, client)
		if status == http.StatusNotFound {
			continue
		}
		if err != nil || prm == nil || len(prm.AuthorizationServers) == 0 {
			return nil, nil, errors.New("protected resource discovery failed validation")
		}
		c.Resource, c.MetadataURL, c.ResourceMeta = prm.Resource, location.metadata, prm
		break
	}
	if c.ResourceMeta == nil {
		return nil, nil, errors.New("protected resource metadata not found")
	}
	issuer := c.ResourceMeta.AuthorizationServers[0]
	// Reject 400/401/etc rather than letting SDK interpret them as absence.
	client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		resp, err := baseTransport.RoundTrip(r)
		if err == nil && resp.StatusCode == http.StatusOK {
			c.IssuerMetadataURL = r.URL.String()
		}
		if err == nil && resp.StatusCode >= 400 && resp.StatusCode != http.StatusNotFound {
			_ = resp.Body.Close()
			return nil, errors.New("authorization metadata refused")
		}
		return resp, err
	})
	asm, err := auth.GetAuthServerMetadata(ctx, issuer, client)
	if err != nil || asm == nil || asm.Issuer != issuer || asm.AuthorizationEndpoint == "" || asm.TokenEndpoint == "" || !slices.Contains(asm.CodeChallengeMethodsSupported, "S256") {
		return nil, nil, errors.New("authorization metadata requires exact issuer and S256 PKCE")
	}
	for _, endpoint := range []string{asm.Issuer, asm.AuthorizationEndpoint, asm.TokenEndpoint, asm.RegistrationEndpoint, asm.RevocationEndpoint} {
		if endpoint != "" && !secureAuthURL(endpoint) {
			return nil, nil, errors.New("authorization metadata contains unsafe endpoint")
		}
	}
	c.IssuerMeta = asm
	if len(scopes) == 0 {
		scopes = c.ResourceMeta.ScopesSupported
	}
	return c, scopes, nil
}

// Host-owned DCR uses the public SDK API, retaining its complete response beyond
// handler lifetime. The handler receives exactly that issuer-qualified client.
func registerAuthorization(ctx context.Context, c, old *credential, registration *config.OAuthRegistration) error {
	if registration.Type == "preregistered" {
		if c.IssuerMeta.Issuer != registration.Issuer {
			return errors.New("configured client issuer does not match discovered issuer")
		}
		c.Registration = &oauthex.ClientRegistrationResponse{
			ClientID:                   registration.ClientID,
			ClientRegistrationMetadata: oauthex.ClientRegistrationMetadata{TokenEndpointAuthMethod: "none", RedirectURIs: []string{registration.RedirectURI}},
		}
		return nil
	}
	if old != nil && old.IssuerMeta != nil && old.IssuerMeta.Issuer == c.IssuerMeta.Issuer && old.Resource == c.Resource && old.Registration != nil {
		r := old.Registration
		if r.ClientSecretExpiresAt.IsZero() || time.Now().Before(r.ClientSecretExpiresAt) {
			c.Registration = r
			return nil
		}
	}
	if c.IssuerMeta.RegistrationEndpoint == "" {
		return errors.New("server does not advertise dynamic client registration; configure a pre-registered public client")
	}
	applicationType := "native"
	redirect, _ := url.Parse(registration.RedirectURI)
	if ip := net.ParseIP(redirect.Hostname()); redirect.Scheme == "https" && redirect.Hostname() != "localhost" && (ip == nil || !ip.IsLoopback()) {
		applicationType = "web"
	}
	r, err := oauthex.RegisterClient(ctx, c.IssuerMeta.RegistrationEndpoint, &oauthex.ClientRegistrationMetadata{
		RedirectURIs: []string{registration.RedirectURI}, TokenEndpointAuthMethod: "none", ApplicationType: applicationType,
		GrantTypes: []string{"authorization_code", "refresh_token"}, ResponseTypes: []string{"code"}, ClientName: "Ky MCP",
	}, authClient())
	if err != nil || r == nil || r.ClientID == "" || !slices.Contains(r.RedirectURIs, registration.RedirectURI) {
		return errors.New("dynamic registration failed or changed the intended redirect")
	}
	method := r.TokenEndpointAuthMethod
	if method == "" {
		method = "client_secret_basic" // RFC 7591 default
	}
	if method != "none" && method != "client_secret_post" && method != "client_secret_basic" || method != "none" && r.ClientSecret == "" {
		return errors.New("registration selected unsupported client authentication")
	}
	r.TokenEndpointAuthMethod = method
	c.Registration = r
	return nil
}

// Feed the SDK the validated discovery snapshot, not a second mutable issuer
// selection. Only the token endpoint may receive code/client credentials. GET
// snapshots contain metadata, never bearer headers. No OAuthHandler is installed
// on the MCP transport, so SDK 401/403 reposts cannot run.
func loginClient(c *credential) *http.Client {
	client := authClient()
	base := client.Transport
	client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet {
			var value any
			if r.URL.String() == c.MetadataURL {
				value = c.ResourceMeta
			} else if r.URL.String() == c.IssuerMetadataURL {
				meta := *c.IssuerMeta
				// SDK pre-registration otherwise chooses a method from server-wide
				// preference rather than the method returned for this client.
				method := c.Registration.TokenEndpointAuthMethod
				if method == "none" {
					method = "client_secret_post"
				}
				meta.TokenEndpointAuthMethodsSupported = []string{method}
				value = &meta
			} else {
				return &http.Response{StatusCode: http.StatusNotFound, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
			}
			data, _ := json.Marshal(value)
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader(data)), Request: r}, nil
		}
		if r.Method != http.MethodPost || r.URL.String() != c.IssuerMeta.TokenEndpoint {
			return nil, errors.New("OAuth exchange changed intended endpoint")
		}
		return base.RoundTrip(r)
	})
	return client
}

func loginAuthorization(ctx context.Context, store *credentialStore, connection *config.Connection, out io.Writer) error {
	return store.locked(ctx, func() error {
		old, err := store.read()
		if err != nil {
			return err
		}
		c, scopes, err := discoverAuthorization(ctx, connection.URL)
		if err != nil {
			return err
		}
		registration := connection.Auth.Registration
		listener, err := listenCallback(registration)
		if err != nil {
			return err
		}
		defer func() { _ = listener.Close() }()
		if err = registerAuthorization(ctx, c, old, registration); err != nil {
			return err
		}
		sameGrant := old != nil && old.Resource == c.Resource && old.IssuerMeta != nil && old.IssuerMeta.Issuer == c.IssuerMeta.Issuer && old.Registration != nil && old.Registration.ClientID == c.Registration.ClientID
		if sameGrant {
			for _, scope := range old.Scopes {
				if !slices.Contains(scopes, scope) {
					scopes = append(scopes, scope)
				}
			}
		}
		// Save registration even if consent is canceled. Retain an existing grant
		// until successful replacement; never claim a canceled login logged it out.
		pending := *c
		if sameGrant && old.Token != nil {
			pending = *old
		}
		if err := store.write(&pending); err != nil {
			return err
		}
		pre := &oauthex.ClientCredentials{Issuer: c.IssuerMeta.Issuer, ClientID: c.Registration.ClientID}
		if c.Registration.ClientSecret != "" {
			pre.ClientSecretAuth = &oauthex.ClientSecretAuth{ClientSecret: c.Registration.ClientSecret}
		}
		handler, err := auth.NewAuthorizationCodeHandler(&auth.AuthorizationCodeHandlerConfig{
			PreregisteredClient: pre, RedirectURL: registration.RedirectURI, Client: loginClient(c),
			RequestRefreshToken: true, AcceptUnadvertisedIss: true,
			ScopeFilter: func([]string) []string { return scopes },
			AuthorizationCodeFetcher: func(ctx context.Context, args *auth.AuthorizationArgs) (*auth.AuthorizationResult, error) {
				return fetchCallback(ctx, listener, registration.RedirectURI, c.IssuerMeta, args.URL, out)
			},
			NewTokenSource: func(_ context.Context, cfg *oauth2.Config, token *oauth2.Token) (oauth2.TokenSource, error) {
				c.Token = token
				c.Scopes, c.ScopeKnown = tokenScopes(token, cfg.Scopes)
				if err := store.write(c); err != nil {
					return nil, err
				}
				return oauth2.StaticTokenSource(token), nil
			},
		})
		if err != nil {
			return errors.New("OAuth handler configuration failed")
		}
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, c.Resource, nil)
		header := make(http.Header)
		header.Set("WWW-Authenticate", fmt.Sprintf("Bearer resource_metadata=%q", c.MetadataURL))
		if err := handler.Authorize(ctx, req, &http.Response{StatusCode: 401, Header: header, Body: io.NopCloser(strings.NewReader(""))}); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return errors.New("OAuth login failed or canceled; no durable authorization success established")
		}
		_, err = fmt.Fprintln(out, "OAuth credentials saved. Reopen/restart to discover tools; pending calls are not replayed.")
		return err
	})
}

func tokenScopes(token *oauth2.Token, fallback []string) ([]string, bool) {
	if scope, ok := token.Extra("scope").(string); ok {
		return strings.Fields(scope), true
	}
	return append([]string(nil), fallback...), false
}

// Each send reads disk under the interprocess lock. Refresh happens before its
// first POST, never after a rejected/uncertain POST; logout changes generation.
func oauthCredential(ctx context.Context, store *credentialStore, generation string) (string, error) {
	var value string
	err := store.locked(ctx, func() error {
		c, err := store.read()
		if err != nil {
			return err
		}
		if c == nil || c.Generation != generation || c.Token == nil || c.IssuerMeta == nil || c.Registration == nil || c.RefreshPending {
			return errAuthRequired
		}
		if !c.Registration.ClientSecretExpiresAt.IsZero() && !time.Now().Before(c.Registration.ClientSecretExpiresAt) {
			return errAuthRequired
		}
		if !c.Token.Valid() {
			if c.Token.RefreshToken == "" {
				return errAuthRequired
			}
			client := refreshClient(c)
			refreshCtx := context.WithValue(ctx, oauth2.HTTPClient, client)
			style := oauth2.AuthStyleInParams
			if c.Registration.TokenEndpointAuthMethod == "client_secret_basic" {
				style = oauth2.AuthStyleInHeader
			}
			cfg := oauth2.Config{
				ClientID: c.Registration.ClientID, ClientSecret: c.Registration.ClientSecret,
				Endpoint: oauth2.Endpoint{TokenURL: c.IssuerMeta.TokenEndpoint, AuthStyle: style},
			}
			// Journal before rotation: a crash/lost save must not let another
			// owner replay a possibly consumed refresh token.
			c.RefreshPending = true
			if err := store.write(c); err != nil {
				return err
			}
			token, err := cfg.TokenSource(refreshCtx, c.Token).Token()
			if err != nil {
				// A rejected or lost rotation is not automatically retried by another
				// process. Keep registration, require deliberate login for this grant.
				c.Token = nil
				if saveErr := store.write(c); saveErr != nil {
					return saveErr
				}
				return errAuthRequired
			}
			if scopes, known := tokenScopes(token, c.Scopes); known {
				c.Scopes, c.ScopeKnown = scopes, true
			}
			c.Token = token
			c.RefreshPending = false
			if err := store.write(c); err != nil {
				return err
			}
		}
		if strings.TrimSpace(c.Token.AccessToken) == "" || strings.ContainsAny(c.Token.AccessToken, "\r\n") {
			return errAuthRequired
		}
		value = c.Token.AccessToken
		return nil
	})
	return value, err
}

func refreshClient(c *credential) *http.Client {
	client := authClient()
	base := client.Transport
	client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodPost || r.URL.String() != c.IssuerMeta.TokenEndpoint {
			return nil, errors.New("refresh target changed")
		}
		if err := r.ParseForm(); err != nil || r.Form.Get("grant_type") != "refresh_token" {
			return nil, errors.New("invalid refresh request")
		}
		r = r.Clone(r.Context())
		r.Form.Set("resource", c.Resource)
		body := r.Form.Encode()
		r.Body, r.ContentLength, r.GetBody = io.NopCloser(strings.NewReader(body)), int64(len(body)), nil
		return base.RoundTrip(r)
	})
	return client
}
