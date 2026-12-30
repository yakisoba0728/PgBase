package pgbase

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/yakisoba0728/PgBase/internal/publicsite"
	adminui "github.com/yakisoba0728/PgBase/ui/admin"
	"golang.org/x/crypto/acme"
	"golang.org/x/crypto/acme/autocert"
)

func (app *App) siteHandlers() (http.Handler, http.Handler, error) {
	uiExtensions := make([]adminui.UIExtension, 0, len(app.options.UIExtensions))
	for _, extension := range app.options.UIExtensions {
		uiExtensions = append(uiExtensions, adminui.UIExtension{Name: extension.Name, FS: extension.FS})
	}
	adminHandler, err := adminui.Handler(uiExtensions)
	if err != nil {
		return nil, nil, fmt.Errorf("initialize administrator UI: %w", err)
	}
	if app.options.PublicDir == "" {
		return adminHandler, nil, nil
	}
	publicHandler, err := publicsite.New(app.options.PublicDir, app.options.PublicSPAFallback)
	if err != nil {
		return nil, nil, fmt.Errorf("initialize public static site: %w", err)
	}
	app.publicSite = publicHandler
	return adminHandler, publicHandler, nil
}

func (o Options) listenAddress() string {
	if o.TLS != nil {
		return o.TLS.Address
	}
	return o.HTTPAddress
}

func newHTTPServer(address string, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              address,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}
}

func serveHTTP(server *http.Server) func(net.Listener) error {
	if server.TLSConfig == nil {
		return server.Serve
	}
	return func(listener net.Listener) error { return server.ServeTLS(listener, "", "") }
}

func (a *App) configureHTTP() error {
	a.httpServer = newHTTPServer(a.options.listenAddress(), a.handler)
	if options := a.options.TLS; options != nil {
		config := &tls.Config{MinVersion: tls.VersionTLS12}
		if len(options.ACMEHosts) == 0 {
			certificate, err := tls.LoadX509KeyPair(options.CertificateFile, options.KeyFile)
			if err != nil {
				return fmt.Errorf("load TLS certificate: %w", err)
			}
			config.Certificates = []tls.Certificate{certificate}
		} else {
			manager := a.configureACME(*options)
			config.GetCertificate = manager.GetCertificate
		}
		a.httpServer.TLSConfig = config
	}
	a.serve = serveHTTP(a.httpServer)
	return nil
}

func (a *App) configureACME(options TLSOptions) *autocert.Manager {
	manager := &autocert.Manager{
		Cache:      autocert.DirCache(options.ACMECacheDirectory),
		Prompt:     autocert.AcceptTOS,
		HostPolicy: autocert.HostWhitelist(options.ACMEHosts...),
	}
	if options.ACMEDirectoryURL != "" {
		manager.Client = &acme.Client{DirectoryURL: options.ACMEDirectoryURL}
	}
	handler := manager.HTTPHandler(acmeRedirectHandler(options.ACMEHosts))
	challenge := newHTTPServer(options.HTTPChallengeAddress, handler)
	a.challengeServer = challenge
	a.startChallenge = func() error {
		listener, err := net.Listen("tcp", challenge.Addr)
		if err != nil {
			return err
		}
		go func() { _ = challenge.Serve(listener) }()
		return nil
	}
	return manager
}

// Run and RunManaged acquire the listener and challenge endpoint as a pair.
// A failed second bind must release the first address.
func (a *App) openListener() (net.Listener, error) {
	listen := a.listen
	if listen == nil {
		listen = net.Listen
	}
	listener, err := listen("tcp", a.options.listenAddress())
	if err != nil {
		return nil, fmt.Errorf("listen for HTTP: %w", err)
	}
	if a.startChallenge != nil {
		if err := a.startChallenge(); err != nil {
			_ = listener.Close()
			return nil, fmt.Errorf("listen for ACME HTTP challenge: %w", err)
		}
	}
	return listener, nil
}

func drainHTTP(ctx context.Context, server *http.Server) error {
	if server == nil {
		return nil
	}
	err := server.Shutdown(ctx)
	if err == nil || errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	if forceErr := forceCloseHTTP(ctx, server); forceErr != nil && !errors.Is(forceErr, http.ErrServerClosed) {
		return errors.Join(err, forceErr)
	}
	return err
}

func forceCloseHTTP(ctx context.Context, server *http.Server) error {
	result := make(chan error, 1)
	go func() { result <- server.Close() }()
	var err error
	select {
	case err = <-result:
	default:
		select {
		case err = <-result:
		case <-ctx.Done():
			err = ctx.Err()
		}
	}
	if err == nil {
		return nil
	}
	return fmt.Errorf("force close HTTP server: %w", err)
}

func acmeRedirectHandler(allowedHosts []string) http.Handler {
	allowed := make(map[string]struct{}, len(allowedHosts))
	for _, host := range allowedHosts {
		allowed[host] = struct{}{}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(r.Host), "."))
		if hostname, _, err := net.SplitHostPort(host); err == nil {
			host = strings.TrimSuffix(hostname, ".")
		} else if strings.Contains(host, ":") {
			http.Error(w, "invalid host", http.StatusBadRequest)
			return
		}
		if _, ok := allowed[host]; !ok {
			http.Error(w, "invalid host", http.StatusBadRequest)
			return
		}
		http.Redirect(w, r, "https://"+host+r.URL.RequestURI(), http.StatusTemporaryRedirect)
	})
}
