# Check the platform's status

When your app is slow or unreachable, or a build waits for a long time, the status page tells you
whether the problem is on FodyCloud's side. This page explains how to read it.

**You need:** nothing. The status page is public; you don't need to log in. If the footer of the
dashboard has no **Status** link, the platform doesn't publish a status page.

## Open the status page

Select **Status** in the footer of any page, or go to `https://status.fodycloud.example/`.

The page updates every 30 seconds. At the top, a banner sums up the platform:
**All systems operational**, **Some systems are degraded**, **Major outage** or
**Maintenance in progress**.

## Read the status of your region

On a platform with several regions, the page has one card per region, such as Europe or
Cameroon. Your app's region is shown on its page in the dashboard. Each card lists:

| Part | What it covers |
|---|---|
| **App hosting** | The servers that run the apps of the region. **Down**: apps of the region are offline. |
| **Builds** | How many builds are waiting, and the average wait over the last hour. **Degraded**: a build has waited more than 10 minutes. |
| **Databases** | The PostgreSQL databases of the region's apps. Only on platforms that offer databases. |
| **Backups** | When the region's data was last backed up. **Degraded** after 26 hours without a backup. |

The **Platform** card covers the **Dashboard & API** and **Email** (sign-up, password and
email-change messages). A platform with a single region shows one card with no region name.

Each part shows one of:

- **Operational**: it works.
- **Degraded**: it works, but slowly or only partly.
- **Down**: it doesn't work.
- **Maintenance**: planned work is in progress.
- **No data**: FodyCloud doesn't know yet, for example before the first backup.

Under each part, 90 bars show the last 90 days, the oldest on the left. Hold the pointer over a
bar to see that day's state and how much of the day it was up.

## Incidents and maintenance

When the FodyCloud team knows about a problem, it posts an **incident** at the top of the page,
with updates as it investigates and fixes it. Planned work appears as a **maintenance**, with its
start and end times in UTC. Incidents from the last 14 days are listed under
**Past incidents**.

If one of your apps is in an affected region, the dashboard also shows a banner above every
page, for example "Ongoing incident in Cameroon: Builds are slow", and a planned maintenance a
day before it starts. No email is sent.

## When the status page doesn't load

The status page runs on FodyCloud's main server. When that server is down, the platform's other
servers still serve a copy of the page, at addresses listed at the bottom of the page, such as
`https://cm-1.status.apps.fodycloud.example/`. Note them down while the page works.

A copy carries a banner such as "FodyCloud's main server hasn't reported since 14:02 UTC, 4 Dec.
This is the last status it published, served by the server in Cameroon. This server is up." The
dashboard and the API are then unavailable, but apps on the other servers keep running.

## With a script or an AI assistant

- `https://status.fodycloud.example/status.json`, and `GET /v1/status` on the API, return the
  same data as JSON, with no token. See the [API reference](../developer/api-reference.md#get-status).
- AI assistants check it with the `platform_status` tool; see
  [AI assistants (MCP)](../developer/mcp.md).

## Related

- [Logs and troubleshooting](logs-and-troubleshooting.md), when the problem is in your app
- [Choose a region](choose-a-region.md)
