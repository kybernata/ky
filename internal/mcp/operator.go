package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/kybernata/ky/config"
)

// Operate is shared by full/inline/headless compositions before opening history,
// providers or extensions. Status is strictly offline, including disabled entries.
func Operate(ctx context.Context, cfg config.MCPConfig, namespace string, args []string, out io.Writer) error {
	if len(args) == 0 || args[0] == "--help" {
		_, err := fmt.Fprintln(out, "mcp status [server] (offline) | mcp login <server> | mcp logout <server>\nLogin prints a private browser URL; callback is on the Ky host. Reopen/restart after login.")
		return err
	}
	verb := args[0]
	if len(args) > 2 || verb != "status" && verb != "login" && verb != "logout" || verb != "status" && len(args) != 2 {
		return errors.New("usage: mcp status [server] | mcp login <server> | mcp logout <server>")
	}
	var names []string
	if len(args) == 2 {
		if _, ok := cfg.Servers[args[1]]; !ok {
			return errors.New("MCP server is not configured")
		}
		names = []string{args[1]}
	} else {
		for name := range cfg.Servers {
			names = append(names, name)
		}
		slices.Sort(names)
	}
	for _, name := range names {
		server := cfg.Servers[name]
		connection := server.Connection
		if verb != "status" && (!cfg.Enabled || !server.Enabled) {
			return errors.New("MCP server is disabled; no endpoint, refresh or login contacted")
		}
		mode := "none"
		if connection != nil && connection.Auth != nil {
			mode = connection.Auth.Type
		}
		if verb != "status" && mode != "oauth" {
			if mode == "bearer" && verb == "logout" {
				return errors.New("bearer credentials belong to the external environment source; logout cannot erase them")
			}
			return errors.New("MCP server does not configure OAuth")
		}
		var store *credentialStore
		var c *credential
		var err error
		if mode == "oauth" {
			store, err = storeFor(namespace, name, connection)
			if err == nil && verb == "status" {
				c, err = store.read()
			}
			if err != nil && verb != "status" {
				return err
			}
		}
		switch verb {
		case "login":
			return loginAuthorization(ctx, store, connection, out)
		case "logout":
			return logoutAuthorization(ctx, store, out)
		case "status":
			state := "not_applicable"
			var expiry time.Time
			var scopes []string
			scopeEvidence := "unknown"
			refreshAvailable := false
			if mode == "oauth" {
				state = "auth_required"
				if c != nil && c.Token != nil {
					expiry = c.Token.Expiry
					scopes, refreshAvailable = c.Scopes, c.Token.RefreshToken != ""
					scopeEvidence = "requested_not_confirmed"
					if c.ScopeKnown {
						scopeEvidence = "token_response"
					}
					state = "cached"
					if !c.Token.Valid() {
						state = "expired"
					}
					if c.RefreshPending {
						state = "auth_required"
					}
				}
				if err != nil {
					state = "storage_unavailable"
				}
			}
			// No endpoint URLs, client IDs, auth links, codes, tokens or session IDs.
			if err := json.NewEncoder(out).Encode(struct {
				Server           string    `json:"server"`
				Enabled          bool      `json:"enabled"`
				Auth             string    `json:"auth"`
				State            string    `json:"credential_state"`
				Expiry           time.Time `json:"expiry"`
				Offline          bool      `json:"offline"`
				Scopes           []string  `json:"scopes,omitempty"`
				ScopeEvidence    string    `json:"scope_evidence"`
				RefreshAvailable bool      `json:"refresh_available"`
			}{name, cfg.Enabled && server.Enabled, mode, state, expiry, true, scopes, scopeEvidence, refreshAvailable}); err != nil {
				return err
			}
		}
	}
	return nil
}

func logoutAuthorization(ctx context.Context, store *credentialStore, out io.Writer) error {
	return store.locked(ctx, func() error {
		c, err := store.read()
		invalid := errors.Is(err, errInvalidCredential)
		if err != nil && !invalid {
			return err
		}
		// Invalidate locally before attempting any network operation. Keep no
		// secrets in the tombstone; an in-flight request cannot be undone.
		if err := store.write(newCredential()); err != nil {
			return err
		}
		remote := "remote revocation unsupported; provider grant may remain (use the service's connected-app settings)"
		if invalid {
			remote = "invalid record cleared without trusting its revocation metadata; provider grant may remain (use the service's connected-app settings)"
		}
		if c != nil && c.Token != nil && c.IssuerMeta != nil && c.IssuerMeta.RevocationEndpoint != "" && c.Registration != nil {
			remote = "remote revocation failed; provider grant may remain (use the service's connected-app settings)"
			if revokeAuthorization(ctx, c) == nil {
				remote = "revocation endpoint accepted the request; this is not independent proof the provider grant was removed"
			}
		}
		_, err = fmt.Fprintln(out, "Removed selected credentials locally; future sends by old owners are refused, not effects already in flight; "+remote+".")
		return err
	})
}

// RFC 7009 form request; SDK v1.9.0 has metadata but no revocation helper.
// Revoke only this record's tokens, never a provider-wide or unrelated grant.
func revokeAuthorization(ctx context.Context, c *credential) error {
	for _, item := range []struct{ token, hint string }{{c.Token.RefreshToken, "refresh_token"}, {c.Token.AccessToken, "access_token"}} {
		if item.token == "" {
			continue
		}
		form := url.Values{"token": {item.token}, "token_type_hint": {item.hint}, "client_id": {c.Registration.ClientID}}
		method := c.Registration.TokenEndpointAuthMethod
		if method == "client_secret_post" {
			form.Set("client_secret", c.Registration.ClientSecret)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.IssuerMeta.RevocationEndpoint, strings.NewReader(form.Encode()))
		if err != nil {
			return errors.New("invalid revocation endpoint")
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if method == "client_secret_basic" {
			req.SetBasicAuth(url.QueryEscape(c.Registration.ClientID), url.QueryEscape(c.Registration.ClientSecret))
		}
		resp, err := authClient().Do(req)
		if err != nil {
			return errors.New("revocation failed")
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return errors.New("revocation refused")
		}
	}
	return nil
}
