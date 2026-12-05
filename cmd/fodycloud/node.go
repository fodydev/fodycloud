// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/fodydev/fodycloud/internal/config"
	"github.com/fodydev/fodycloud/internal/nodeapi"
)

// runNode runs the agent of a server other than the control plane's: it
// takes operations from the control plane and runs them on this server.
func runNode(ctx context.Context, log *slog.Logger) error {
	cfg, err := config.LoadNode()
	if err != nil {
		return err
	}
	b, err := os.ReadFile(cfg.NodeTokenFile)
	if err != nil {
		return fmt.Errorf("node token: %w", err)
	}
	token := strings.TrimSpace(string(b))
	if !strings.HasPrefix(token, "fcn_") {
		return errors.New("node token: " + cfg.NodeTokenFile + " doesn't hold an fcn_ token")
	}
	client, err := nodeClient(cfg.CAFile)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(cfg.WorkDir, 0o700); err != nil {
		return err
	}
	local, _ := newLocal(cfg)
	go func() { // builds wait for it, operations don't
		if err := local.Builder.EnsureBuilder(ctx); err != nil {
			log.Error("buildx builder not ready (builds will fail until it is)", "err", err)
		}
	}()
	log.Info("fodycloud node agent", "node", cfg.NodeName, "control_plane", cfg.ControlURL, "version", Version)
	a := &nodeapi.Agent{URL: cfg.ControlURL, Token: token, Version: Version, Runtime: local, HTTP: client, Log: log,
		ZoneFile: cfg.DNSZoneFile, Health: healthConfig(cfg, local), Region: cfg.Region}
	if cfg.DNSZoneFile != "" {
		a.PingHost = cfg.NodeName + ".ping." + cfg.AppsDomain()
		a.PingOrigin = "https://dashboard." + cfg.BaseDomain
		if cfg.StatusPage {
			// This server's copy of the status page (service.StatusCopyHost).
			a.StatusHost = cfg.NodeName + ".status." + cfg.AppsDomain()
			a.StatusFile = filepath.Join(filepath.Dir(cfg.WorkDir), "status.json")
		}
	}
	if r := certRetrier(cfg, log, a.PingHost, a.StatusHost); r != nil {
		go r.Run(ctx)
	}
	if cfg.WakeAddr != "" {
		// Visitors of this server's sleeping, stopped or unknown apps
		// (Traefik's catch-all), forwarded to the control plane's wake page.
		srv := &http.Server{Addr: cfg.WakeAddr, Handler: a.WakeHandler(), ReadHeaderTimeout: 10 * time.Second}
		go func() {
			if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Error("wake listener", "addr", cfg.WakeAddr, "err", err)
			}
		}()
		defer srv.Close()
	}
	a.Run(ctx)
	return nil
}

// nodeClient is the agent's HTTP client: the system's CAs, plus caFile
// when set (a private CA, on test platforms).
// nodeNotify emails the admins through the control plane (POST
// /v1/notify): on a node, the host scripts' alerts (backups, disk, memory,
// certificates) have no control plane to run `admin notify` in.
func nodeNotify(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("node notify", flag.ContinueOnError)
	subject := fs.String("subject", "", "the email's subject (the node's name is added)")
	body := fs.String("body", "", "the email's text")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*subject) == "" {
		return errors.New("usage: fodycloud node notify --subject S [--body B]")
	}
	cfg, err := config.LoadNode()
	if err != nil {
		return err
	}
	b, err := os.ReadFile(cfg.NodeTokenFile)
	if err != nil {
		return fmt.Errorf("node token: %w", err)
	}
	client, err := nodeClient(cfg.CAFile)
	if err != nil {
		return err
	}
	a := &nodeapi.Agent{URL: cfg.ControlURL, Token: strings.TrimSpace(string(b)), HTTP: client}
	return a.Notify(ctx, nodeapi.Notice{Subject: *subject, Body: *body})
}

func nodeClient(caFile string) (*http.Client, error) {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.ResponseHeaderTimeout = 40 * time.Second // polls are answered within 25 s
	if caFile != "" {
		pem, err := os.ReadFile(caFile)
		if err != nil {
			return nil, fmt.Errorf("CA file: %w", err)
		}
		pool, err := x509.SystemCertPool()
		if err != nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("CA file %s: no PEM certificate", caFile)
		}
		tr.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	}
	return &http.Client{Transport: tr}, nil
}
