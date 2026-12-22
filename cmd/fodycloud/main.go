// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

// Command fodycloud is FodyCloud in one binary: the control plane
// (dashboard, REST API, MCP server, build/deploy worker, monitor), the agent
// of the other servers that run apps, the apps' DNS server, and the admin
// CLI.
//
//	fodycloud serve                  the control plane
//	fodycloud node                   a server's agent
//	fodycloud node notify            an alert from a server's host scripts
//	fodycloud dns [check]            the DNS server of apps.<domain>
//	fodycloud migrate                apply the database migrations
//	fodycloud admin …                accounts, plans, bans, regions (see usage)
//
// Students and admins are separate accounts.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/fodydev/fodycloud/internal/acme"
)

// Version is set at build time.
var Version = "dev"

func main() {
	log, err := newLogger(os.Stderr, os.Getenv, isCommand(os.Args[1:]))
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
	acme.SetLogger(log.With("component", "acme"))
	if len(os.Args) < 2 {
		usage()
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	switch os.Args[1] {
	case "serve":
		err = serve(ctx, log)
	case "node":
		if len(os.Args) > 2 && os.Args[2] == "notify" { // used by the node's host scripts
			err = nodeNotify(ctx, os.Args[3:])
			break
		}
		err = runNode(ctx, log)
	case "dns":
		err = runDNS(ctx, log, os.Args[2:])
	case "migrate":
		err = withApp(ctx, log, func(a *app) error { return nil })
	case "admin":
		err = admin(ctx, log, os.Args[2:])
	case "version":
		fmt.Println(Version)
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

// isCommand tells a one-off command (admin, migrate, node notify, dns check)
// from a long-running service (serve, node, dns), for the log level.
func isCommand(args []string) bool {
	if len(args) == 0 {
		return true
	}
	switch args[0] {
	case "serve":
		return false
	case "dns": // dns check is a command
		return len(args) > 1 && args[1] == "check"
	case "node":
		return len(args) > 1 && args[1] == "notify"
	}
	return true
}

func usage() {
	fmt.Fprintln(os.Stderr, `usage: fodycloud serve | node | dns | migrate | admin | version

  serve    the control plane (dashboard, API, MCP, worker, monitor)
  node     the agent of another server that runs apps (FC_CONTROL_URL, FC_NODE_TOKEN_FILE);
           node notify --subject S [--body B]: an alert from its host scripts, emailed to the admins
  dns      the DNS server of apps.<domain>, with several servers (FC_DNS_NAMESERVERS, FC_DNS_DEFAULT_IP); dns check: is it answering

students:
       fodycloud admin create-user  --email E                  (password in FC_NEW_PASSWORD, or --password P)
       fodycloud admin create-token --email E --name N [--scopes apps:read,apps:write]
       fodycloud admin set-plan     --email E --plan PLAN [--until YYYY-MM-DD] [--note TEXT]
       fodycloud admin revoke-plan  --email E
       fodycloud admin expire
       fodycloud admin ban          --email E --reason TEXT
       fodycloud admin unban        --email E
       fodycloud admin ban-repo     --repo URL [--reason TEXT]
       fodycloud admin unban-repo   --repo URL
       fodycloud admin notify       --subject S --body B         (emails every admin)
       fodycloud admin nodes                                     (regions and servers)
       fodycloud admin set-region   --name REGION --status open|closed
       fodycloud admin set-node     --name SERVER --status active|draining
       fodycloud admin move-app     --app NAME --node SERVER      (copies its data; it stops meanwhile)

admins (separate accounts: they can't use the dashboard):
       fodycloud admin create-admin         --email E          (password in FC_NEW_PASSWORD, or --password P)
       fodycloud admin reset-admin-password --email E          (signs the admin out, revokes their admin tokens)
       fodycloud admin create-admin-token   --email E --name N (works only on /v1/admin)
       fodycloud admin check-storage                          (measure volumes and databases, apply database size limits now)
       fodycloud admin list-admins
       fodycloud admin remove-admin         --email E          (refuses to remove the last admin)`)
	os.Exit(2)
}
