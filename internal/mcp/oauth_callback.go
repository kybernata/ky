package mcp

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/kybernata/ky/config"
	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
)

func listenCallback(registration *config.OAuthRegistration) (net.Listener, error) {
	u, err := url.Parse(registration.RedirectURI)
	if err != nil {
		return nil, errors.New("invalid OAuth callback")
	}
	address := u.Host
	var tlsConfig *tls.Config
	if u.Scheme == "https" {
		pair, err := tls.LoadX509KeyPair(registration.TLSCertFile, registration.TLSKeyFile)
		if err != nil {
			return nil, errors.New("OAuth callback TLS files unavailable or invalid; no registration started")
		}
		certificate, err := x509.ParseCertificate(pair.Certificate[0])
		if err != nil || certificate.VerifyHostname(u.Hostname()) != nil || time.Now().Before(certificate.NotBefore) || time.Now().After(certificate.NotAfter) {
			return nil, errors.New("OAuth callback certificate must be current and match redirect hostname; no registration started")
		}
		address = registration.ListenAddress
		tlsConfig = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{pair}}
	} else if u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.Port() == "" || u.Port() == "0" {
		return nil, errors.New("OAuth requires configured IPv4 loopback HTTP or HTTPS callback")
	}
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return nil, errors.New("OAuth callback port unavailable; no browser or registration started")
	}
	if tlsConfig != nil {
		return tls.NewListener(listener, tlsConfig), nil
	}
	return listener, nil
}

func fetchCallback(ctx context.Context, listener net.Listener, redirect string, meta *oauthex.AuthServerMeta, authorizationURL string, out io.Writer) (*auth.AuthorizationResult, error) {
	callback, _ := url.Parse(redirect)
	authorize, _ := url.Parse(authorizationURL)
	expectedState := authorize.Query().Get("state")
	type result struct {
		auth *auth.AuthorizationResult
		err  error
	}
	received := make(chan result, 1)
	var mu sync.Mutex
	complete := false
	server := &http.Server{ReadHeaderTimeout: 5 * time.Second, ErrorLog: log.New(io.Discard, "", 0), Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		// The explicitly exposed HTTPS listener is a trusted operator surface.
		// Keep the pending auth URL in memory rather than copying it into chat.
		if callback.Scheme == "https" && r.Method == http.MethodGet && r.Host == callback.Host && r.URL.EscapedPath() == "/" && r.URL.RawQuery == "" {
			w.Header().Set("Location", authorizationURL)
			w.WriteHeader(http.StatusSeeOther)
			return
		}
		q, err := url.ParseQuery(r.URL.RawQuery)
		valid := err == nil && r.Method == http.MethodGet && r.Host == callback.Host && r.URL.EscapedPath() == callback.EscapedPath()
		for _, key := range []string{"state", "iss", "code", "error", "error_description", "error_uri"} {
			if len(q[key]) > 1 {
				valid = false
			}
		}
		iss := q.Get("iss")
		valid = valid && expectedState != "" && q.Get("state") == expectedState && (iss == meta.Issuer || iss == "" && !meta.AuthorizationResponseIssParameterSupported)
		valid = valid && ((q.Get("code") != "") != (q.Get("error") != ""))
		if !valid {
			http.Error(w, "Uncorrelated or invalid callback; login is still pending.", http.StatusBadRequest)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if complete {
			http.Error(w, "Callback already received.", http.StatusConflict)
			return
		}
		complete = true
		if q.Get("error") != "" {
			received <- result{err: errors.New("authorization declined or failed")}
		} else {
			received <- result{auth: &auth.AuthorizationResult{Code: q.Get("code"), State: q.Get("state"), Iss: iss}}
		}
		_, _ = fmt.Fprintln(w, "Callback received. Return to the operator terminal for the authorization outcome.")
	})}
	serveError := make(chan error, 1)
	go func() { serveError <- server.Serve(listener) }()
	defer func() { _ = server.Close() }()
	// The operator channel and opt-in HTTPS entry point carry the auth URL.
	// No stdin, browser opener, inference, logging, hooks or history is involved.
	if _, err := fmt.Fprintf(out, "Authorize issuer %q, requested scopes %q.\nCallback is on the Ky host: %s\nOpen this URL in your browser (do not share it):\n%s\n", meta.Issuer, authorize.Query().Get("scope"), redirect, authorizationURL); err != nil {
		return nil, errors.New("operator authorization output unavailable")
	}
	select {
	case got := <-received:
		return got.auth, got.err
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-serveError:
		return nil, errors.New("OAuth callback listener stopped")
	}
}
