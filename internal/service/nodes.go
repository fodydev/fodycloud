// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package service

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/fodydev/fodycloud/internal/appsdns"
	"github.com/fodydev/fodycloud/internal/auth"
)

// querier is a pool or a transaction.
type querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// Regions and nodes (migration 0003): a node is a server that runs apps, a
// region the place it stands in. Every app lives on one node: its
// containers, image, volume, cache and database are all there. The primary
// node is the control plane's own server; apps and deployments with no node
// (created by a release without regions) belong to it.

// Region is a place students can host apps in.
type Region struct {
	Name   string `json:"name"`
	Label  string `json:"label"`
	Status string `json:"status"` // open | closed
	// PingURL answers 204 from one of the region's servers: the dashboard
	// times it to suggest the closest region. Empty when the region takes
	// no new apps or the platform has no apps' DNS.
	PingURL string `json:"ping_url,omitempty"`
}

// Node is a server that runs apps.
type Node struct {
	Name         string     `json:"name"`
	Region       string     `json:"region"`
	PublicIP     string     `json:"public_ip"`
	Status       string     `json:"status"` // active | draining
	Primary      bool       `json:"primary"`
	LastSeen     *time.Time `json:"last_seen,omitempty"`
	AgentVersion string     `json:"agent_version"`
	Apps         int        `json:"apps"`
	// AppNames lists the apps of a draining server (the first 100), for
	// admins to move them off it.
	AppNames []string `json:"app_names,omitempty"`
	// Reachable: the primary, or an agent heard from in the last two minutes.
	Reachable bool `json:"reachable"`
}

// NodeSilentAfter is how long without a heartbeat makes a node unreachable.
const NodeSilentAfter = 2 * time.Minute

// reachable: the primary node (this process), or an agent heard from
// within NodeSilentAfter.
func reachable(primary bool, lastSeen *time.Time, now time.Time) bool {
	return primary || (lastSeen != nil && now.Sub(*lastSeen) < NodeSilentAfter)
}

// PrimaryNode describes the control plane's own server, from its
// configuration (FC_REGION, FC_REGION_LABEL, FC_NODE_NAME).
type PrimaryNode struct {
	Region      string
	RegionLabel string
	Node        string
	PublicIP    string
	// NoApps keeps students' apps off this server, which holds the Docker
	// socket and the platform's secrets (apps_on_control_plane = false): it
	// stays draining, so apps go to the other servers.
	NoApps bool
}

// errNoApps: an admin tried to open the control plane's server to apps.
var errNoApps = invalid("this server is kept free of students' apps by the platform's settings")

var validPlaceName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,30}$`)

// ValidatePlaceName checks a region or node name.
func ValidatePlaceName(kind, name string) error {
	if !validPlaceName.MatchString(name) {
		return invalid("%s name %q: use lower-case letters, digits and dashes, starting with a letter (at most 31)", kind, name)
	}
	return nil
}

// RegisterPrimary records the primary node and its region at startup. The
// region's label and the node's address follow the configuration; their
// status (closed, draining) is left to the admins.
func (s *Service) RegisterPrimary(ctx context.Context, p PrimaryNode) error {
	if err := ValidatePlaceName("region", p.Region); err != nil {
		return err
	}
	if err := ValidatePlaceName("node", p.Node); err != nil {
		return err
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := upsertRegion(ctx, tx, p.Region, p.RegionLabel); err != nil {
		return err
	}
	// Renaming the primary node (FC_NODE_NAME) renames its row: the same
	// server, so its apps and jobs follow (ON UPDATE CASCADE). The new name
	// can't be another server's.
	var taken bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM nodes WHERE name=$1 AND NOT is_primary)`, p.Node).Scan(&taken); err != nil {
		return err
	}
	if taken {
		return fmt.Errorf("node %s is another server: choose another name for this one", p.Node)
	}
	if _, err := tx.Exec(ctx, `UPDATE nodes SET name=$1 WHERE is_primary AND name<>$1`, p.Node); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO nodes(name, region, public_ip, is_primary) VALUES ($1,$2,$3,TRUE)
		ON CONFLICT (name) DO UPDATE SET region=EXCLUDED.region, public_ip=EXCLUDED.public_ip, is_primary=TRUE`,
		p.Node, p.Region, p.PublicIP); err != nil {
		return err
	}
	if p.NoApps {
		// Apps already there keep running until an admin moves them.
		if _, err := tx.Exec(ctx, `UPDATE nodes SET status='draining' WHERE name=$1`, p.Node); err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	s.primary = p
	return nil
}

// upsertRegion records a region with its label from the configuration
// (its name when empty); its status is the admins'.
func upsertRegion(ctx context.Context, tx pgx.Tx, name, label string) error {
	label = cmp.Or(strings.TrimSpace(label), name)
	_, err := tx.Exec(ctx, `INSERT INTO regions(name, label) VALUES ($1,$2)
		ON CONFLICT (name) DO UPDATE SET label=EXCLUDED.label`, name, label)
	return err
}

// RemoteNode is a node with an agent, as the operator configured it
// (FC_NODES_FILE, rendered by OpenTofu).
type RemoteNode struct {
	Name        string `json:"name"`
	Region      string `json:"region"`
	RegionLabel string `json:"region_label"`
	PublicIP    string `json:"public_ip"`
	TokenSHA256 string `json:"token_sha256"` // hex SHA-256 of its agent's token
}

var hexSHA256 = regexp.MustCompile(`^[0-9a-f]{64}$`)

// RegisterNodes records the remote nodes and their regions at startup.
// Nodes missing from the list keep their row (their apps still name them)
// but lose their token, so their agent can no longer connect.
func (s *Service) RegisterNodes(ctx context.Context, list []RemoteNode) error {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	names := []string{}
	for _, n := range list {
		if err := ValidatePlaceName("region", n.Region); err != nil {
			return err
		}
		if err := ValidatePlaceName("node", n.Name); err != nil {
			return err
		}
		if n.Name == s.primary.Node {
			return invalid("node %q is the control plane's own server: it can't be listed as a remote node", n.Name)
		}
		if !hexSHA256.MatchString(n.TokenSHA256) {
			return invalid("node %q: token_sha256 must be a hex SHA-256", n.Name)
		}
		if err := upsertRegion(ctx, tx, n.Region, n.RegionLabel); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO nodes(name, region, public_ip, token_hash) VALUES ($1,$2,$3,$4)
			ON CONFLICT (name) DO UPDATE SET region=EXCLUDED.region, public_ip=EXCLUDED.public_ip,
				token_hash=EXCLUDED.token_hash, is_primary=FALSE`,
			n.Name, n.Region, n.PublicIP, n.TokenSHA256); err != nil {
			return err
		}
		names = append(names, n.Name)
	}
	if _, err := tx.Exec(ctx, `UPDATE nodes SET token_hash='' WHERE NOT is_primary AND NOT (name = ANY($1))`, names); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// AuthenticateNode returns the node of an agent token.
func (s *Service) AuthenticateNode(ctx context.Context, token string) (string, error) {
	if !strings.HasPrefix(token, "fcn_") {
		return "", ErrNotFound
	}
	var name string
	err := s.DB.QueryRow(ctx, `SELECT name FROM nodes WHERE token_hash=$1 AND token_hash<>'' AND NOT is_primary`, auth.Hash(token)).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return name, err
}

// Regions lists the regions, open ones first. An open region's PingURL
// is set when one of its servers is active.
func (s *Service) Regions(ctx context.Context) ([]Region, error) {
	all, _, err := s.RegionLists(ctx)
	return all, err
}

// OpenRegions lists the regions a new app can go to: open, with an active
// server. The control plane's own region comes first, as the default.
func (s *Service) OpenRegions(ctx context.Context) ([]Region, error) {
	_, open, err := s.RegionLists(ctx)
	return open, err
}

// RegionLists is Regions and OpenRegions in one query (the dashboard's
// pages show both).
func (s *Service) RegionLists(ctx context.Context) (all, open []Region, err error) {
	return s.regionLists(ctx, s.DB)
}

func (s *Service) regionLists(ctx context.Context, q querier) (all, open []Region, err error) {
	rows, err := q.Query(ctx, `SELECT g.name, g.label, g.status,
			COALESCE((SELECT n.name FROM nodes n WHERE n.region=g.name AND n.status='active' AND n.public_ip<>''
				ORDER BY n.is_primary DESC, n.name LIMIT 1), ''),
			EXISTS (SELECT 1 FROM nodes n WHERE n.region=g.name AND n.status='active')
		FROM regions g ORDER BY g.status DESC, g.label`)
	if err != nil {
		return nil, nil, err
	}
	var g Region
	var pingNode string
	var active bool
	_, err = pgx.ForEachRow(rows, []any{&g.Name, &g.Label, &g.Status, &pingNode, &active}, func() error {
		r := g
		if pingNode != "" && r.Status == "open" {
			r.PingURL = s.pingURL(pingNode)
		}
		all = append(all, r)
		if r.Status == "open" && active {
			open = append(open, r)
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	s.primaryFirst(open)
	return all, open, nil
}

// primaryFirst moves the control plane's region first, keeping the order
// of the others.
func (s *Service) primaryFirst(rs []Region) {
	slices.SortStableFunc(rs, func(a, b Region) int {
		return cmp.Compare(boolInt(b.Name == s.primary.Region), boolInt(a.Name == s.primary.Region))
	})
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// PingHost is the host a node answers latency probes on: two labels under
// the apps' domain, so it never collides with an app's name.
func (s *Service) PingHost(node string) string {
	if s.Deployer == nil || s.Deployer.AppsDomain == "" {
		return ""
	}
	return appsdns.PingHost(node, s.Deployer.AppsDomain)
}

func (s *Service) pingURL(node string) string {
	if !s.AppsDNS {
		return ""
	}
	if h := s.PingHost(node); h != "" {
		return "https://" + h + "/"
	}
	return ""
}

// SetRegionStatus opens a region to new apps or closes it (its apps keep
// running).
func (s *Service) SetRegionStatus(ctx context.Context, a *auth.Admin, name, status string) error {
	if err := requireAdmin(a); err != nil {
		return err
	}
	if status != "open" && status != "closed" {
		return invalid("region status must be open or closed")
	}
	tag, err := s.DB.Exec(ctx, `UPDATE regions SET status=$2 WHERE name=$1`, name, status)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%w: region %q", ErrNotFound, name)
	}
	return nil
}

// AdminAppNames lists every app's name (the first 5000), for the admin
// panel's Move form to suggest.
func (s *Service) AdminAppNames(ctx context.Context, a *auth.Admin) ([]string, error) {
	if err := requireAdmin(a); err != nil {
		return nil, err
	}
	rows, err := s.DB.Query(ctx, `SELECT name FROM apps ORDER BY name LIMIT 5000`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// Nodes lists the nodes with their number of apps (admins only: it shows
// the servers' addresses).
func (s *Service) Nodes(ctx context.Context, a *auth.Admin) ([]Node, error) {
	if err := requireAdmin(a); err != nil {
		return nil, err
	}
	rows, err := s.DB.Query(ctx, `SELECT n.name, n.region, n.public_ip, n.status, n.is_primary, n.last_seen, n.agent_version,
			(SELECT count(*) FROM apps a WHERE a.node = n.name),
			CASE WHEN n.status='draining' THEN ARRAY(SELECT a.name FROM apps a WHERE a.node = n.name
				ORDER BY a.name LIMIT 100) END
		FROM nodes n ORDER BY n.is_primary DESC, n.region, n.name`)
	if err != nil {
		return nil, err
	}
	now := s.now()
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Node, error) {
		var n Node
		err := r.Scan(&n.Name, &n.Region, &n.PublicIP, &n.Status, &n.Primary, &n.LastSeen, &n.AgentVersion, &n.Apps, &n.AppNames)
		n.Reachable = reachable(n.Primary, n.LastSeen, now)
		return n, err
	})
}

// errNoNode means a region has no node accepting new apps.
var errNoNode = errors.New("no server accepts new apps in this region right now; choose another region or try again later")

// placeApp picks the node of a new app in a region ("" = the primary
// node's region, or the first one open when it takes no new apps): among
// the region's active nodes, the one with the fewest apps that aren't
// stopped. The region must be open.
func (s *Service) placeApp(ctx context.Context, q querier, region string) (string, error) {
	if region == "" {
		_, open, err := s.regionLists(ctx, q)
		if err != nil {
			return "", err
		}
		region = s.primary.Region
		if len(open) > 0 {
			region = open[0].Name
		}
	}
	var status string
	err := q.QueryRow(ctx, `SELECT status FROM regions WHERE name=$1`, region).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", invalid("unknown region %q", region)
	}
	if err != nil {
		return "", err
	}
	if status != "open" {
		return "", invalid("the region %q doesn't accept new apps", region)
	}
	var node string
	err = q.QueryRow(ctx, `SELECT n.name FROM nodes n WHERE n.region=$1 AND n.status='active'
		ORDER BY (SELECT count(*) FROM apps a WHERE a.node = n.name
			AND a.status NOT IN ('stopped')), n.name
		LIMIT 1`, region).Scan(&node)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", &QuotaError{Msg: errNoNode.Error()}
	}
	return node, err
}

// SetNodeStatus drains a node (no new apps) or makes it active again.
func (s *Service) SetNodeStatus(ctx context.Context, a *auth.Admin, name, status string) error {
	if err := requireAdmin(a); err != nil {
		return err
	}
	if status != "active" && status != "draining" {
		return invalid("node status must be active or draining")
	}
	if status == "active" && s.primary.NoApps && name == s.primary.Node {
		return errNoApps
	}
	tag, err := s.DB.Exec(ctx, `UPDATE nodes SET status=$2 WHERE name=$1`, name, status)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%w: node %q", ErrNotFound, name)
	}
	return nil
}

// Heartbeat records that a node's agent is alive.
func (s *Service) Heartbeat(ctx context.Context, node, version string) error {
	_, err := s.DB.Exec(ctx, `UPDATE nodes SET last_seen=now(), agent_version=$2 WHERE name=$1`, node, version)
	return err
}

// AppsZone is the apps' DNS records (internal/appsdns): each app's name and
// the public IP of its node, plus "<node>.ping" for each node (its latency
// probe, see PingHost) and, with the status page, "<node>.status" (its copy
// of the page, see StatusCopyHost). Apps of nodes with no known IP are left
// out (the DNS answers them with the control plane's server).
func (s *Service) AppsZone(ctx context.Context) (map[string]string, error) {
	rows, err := s.DB.Query(ctx, `SELECT a.name, n.public_ip FROM apps a
		JOIN nodes n ON n.name = COALESCE(
			-- a move past its build: the name points to the new server already,
			-- so it can get the app's certificate as soon as the app starts there
			(SELECT m.node FROM deployments m WHERE m.app_id=a.id AND m.kind='move' AND m.status='deploying' LIMIT 1),
			a.node)
		WHERE n.public_ip <> ''
		UNION ALL
		SELECT name || $2, public_ip FROM nodes WHERE public_ip <> ''
		UNION ALL
		SELECT name || $3, public_ip FROM nodes WHERE public_ip <> '' AND $1`, s.StatusPage, appsdns.PingSuffix, appsdns.StatusSuffix)
	if err != nil {
		return nil, err
	}
	zone := map[string]string{}
	var name, ip string
	_, err = pgx.ForEachRow(rows, []any{&name, &ip}, func() error {
		zone[name] = ip
		return nil
	})
	s.challenges.zoneRecords(zone) // the wildcard's DNS-01 challenges (certs.go)
	return zone, err
}

// appNodeIP is the public IP of an app's node: where its custom domains
// must point. "" when unknown.
func (s *Service) appNodeIP(ctx context.Context, appID int64) string {
	var ip string
	err := s.DB.QueryRow(ctx, `SELECT n.public_ip FROM apps a
		JOIN nodes n ON n.name = a.node
		WHERE a.id=$1`, appID).Scan(&ip)
	if err != nil || ip == "" {
		return s.PublicIP
	}
	return ip
}
