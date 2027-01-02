// Command unbound-manager serves an HTTPS API that changes settings of an Unbound resolver.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/gringolito/unbound-manager/httpapi"
	"github.com/gringolito/unbound-manager/unbound"
)

const (
	readTimeout = 30 * time.Second
	// Longer than reading a request and the longest change, so its result still reaches the client.
	writeTimeout    = readTimeout + unbound.LongestChange + 15*time.Second
	idleTimeout     = 2 * time.Minute
	shutdownTimeout = writeTimeout
)

type options struct {
	listen, tlsCert, tlsKey, tokenKey string
	tlsClientCA                       string
	configDir, unboundConfig          string
	control, checkconf                string
	debug                             bool
}

func main() {
	var o options

	flag.StringVar(&o.listen, "listen", ":8443", "address to listen on")
	flag.StringVar(&o.tlsCert, "tls-cert", "", "TLS certificate file (required)")
	flag.StringVar(&o.tlsKey, "tls-key", "", "TLS private key file (required)")
	flag.StringVar(&o.tlsClientCA, "tls-client-ca", "",
		"PEM certificate authority; when set, clients need a certificate it signed, as well as a token")
	flag.StringVar(&o.tokenKey, "token-key", "", "PEM public key that verifies bearer tokens (required)")
	flag.StringVar(&o.configDir, "config-dir", "/etc/unbound/unbound-manager.d", "directory the service keeps its settings in")
	flag.StringVar(&o.unboundConfig, "unbound-config", "/etc/unbound/unbound.conf", "Unbound's main configuration file")
	flag.StringVar(&o.control, "unbound-control", "unbound-control", "path of unbound-control")
	flag.StringVar(&o.checkconf, "unbound-checkconf", "unbound-checkconf", "path of unbound-checkconf")
	flag.BoolVar(&o.debug, "debug", false, "also log reads and other detail")
	flag.Parse()

	// Changes are logged at Info, so no setting hides them.
	level := slog.LevelInfo
	if o.debug {
		level = slog.LevelDebug
	}

	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))

	if err := run(o, log); err != nil {
		log.Error("unbound-manager stopped", "error", err)
		os.Exit(1)
	}
}

func run(o options, log *slog.Logger) error {
	if o.tlsCert == "" || o.tlsKey == "" {
		return errors.New("-tls-cert and -tls-key are required")
	}

	if o.tokenKey == "" {
		return errors.New("-token-key is required")
	}

	certificate, err := tls.LoadX509KeyPair(o.tlsCert, o.tlsKey)
	if err != nil {
		return fmt.Errorf("load the TLS certificate: %w", err)
	}

	tlsConfig := &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12}

	if o.tlsClientCA != "" {
		authorities, err := os.ReadFile(o.tlsClientCA)
		if err != nil {
			return fmt.Errorf("read the client certificate authority: %w", err)
		}

		if err := httpapi.RequireClientCertificate(tlsConfig, authorities); err != nil {
			return fmt.Errorf("use the client certificate authority %s: %w", o.tlsClientCA, err)
		}
	}

	publicKey, err := os.ReadFile(o.tokenKey)
	if err != nil {
		return fmt.Errorf("read the token key: %w", err)
	}

	verifier, err := httpapi.NewVerifier(publicKey)
	if err != nil {
		return err
	}

	configDir, err := filepath.Abs(o.configDir)
	if err != nil {
		return fmt.Errorf("resolve -config-dir: %w", err)
	}

	commands := unbound.Commands{ControlPath: o.control, CheckconfPath: o.checkconf, ConfigPath: o.unboundConfig}

	manager, err := unbound.NewManager(configDir, o.unboundConfig, commands, log)
	if err != nil {
		return err
	}
	defer func() {
		if err := manager.Close(); err != nil {
			log.Warn("couldn't close the managed directory", "error", err)
		}
	}()

	// Before listening, so that no request reads a change that Unbound never confirmed.
	if err := manager.Recover(context.Background()); err != nil {
		return err
	}

	server := &http.Server{
		Addr:              o.listen,
		Handler:           httpapi.New(manager, verifier, log),
		TLSConfig:         tlsConfig,
		ReadHeaderTimeout: readTimeout,
		ReadTimeout:       readTimeout,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       idleTimeout,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}

	log.Info("listening", "address", o.listen, "config_dir", configDir,
		"client_certificates", o.tlsClientCA != "")

	return serve(server, log)
}

func serve(server *http.Server, log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	shutdownDone := make(chan error, 1)

	go func() {
		<-ctx.Done()

		log.Info("shutting down")

		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()

		shutdownDone <- server.Shutdown(shutdownCtx)
	}()

	if err := server.ListenAndServeTLS("", ""); !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serve: %w", err)
	}

	return <-shutdownDone
}
