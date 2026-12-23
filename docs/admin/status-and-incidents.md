# Status and incidents

The **Status** page of the admin panel shows each server's health in one place, so you can find
the cause of a problem quickly. From there you also post incidents and plan maintenance, which
students see on the public status page and in the dashboard. This page explains both.

**You need:** an admin account. The public status page exists only when the platform's operator
turned it on; the admin **Status** page always works.

## Check the servers

1. Select **Status** in the admin panel's menu.

   **Servers** shows a card for every server, the control plane's first, marked **up** or
   **unreachable** (no news for 2 minutes). Each server sends a health report every minute:

   | Line | Shows |
   |---|---|
   | **Memory**, **Disk** | How much is used. Yellow from 75%, red from 90%. |
   | **Load** | The load average and the number of CPUs. |
   | **Apps' DNS**, **Databases** | Whether the server's DNS answers for the apps' domain, and whether its PostgreSQL for the apps' databases answers. |
   | **Certificate** | When the server's first TLS certificate expires. |
   | **Last backup** | How long ago its last backup succeeded, and whether it was copied **off-site**. |
   | **Agent**, **Version** | When the server's agent was last heard from, the round trip to the control plane in milliseconds, and the agent's version. The control plane's server has no agent. |

   Dates and times show in your own time zone; hover over one to see it in UTC.

2. Read the bottom of each card: its problems in red, or **No problems**. A server shows a problem when:

   - it hasn't been heard from for 2 minutes (**unreachable**), or its last report is more than
     5 minutes old;
   - its disk is 90% full or more, or 90% of its memory is used;
   - the apps' DNS or PostgreSQL doesn't answer;
   - apps keep restarting in a loop (usually the app's own fault: see its logs);
   - a certificate expires within 7 days;
   - no backup succeeded in the last 26 hours.

   Pass these on to the platform's operator with the server's name.

Below the servers, **Email outbox** counts the emails waiting to be sent, and **Stuck jobs** lists
jobs queued for more than 10 minutes, and jobs still running 5 minutes after their time limit:
25 minutes for a build and 50 for a move with the default limits (a move builds the app, then
copies its data).

## What the public status page shows

Students see a summary per region, computed every 30 seconds, without server names. Its
thresholds are looser than the ones above, so you can act first:

- **App hosting** is **Degraded** when some of the region's servers are unreachable, or a disk
  or the memory is 95% used; **Down** when none answers.
- **Builds** is **Degraded** when a build has waited more than 10 minutes, **Down** when no
  server of the region answers.
- **Databases** is **Degraded** or **Down** when some or all of the region's PostgreSQL servers
  don't answer.
- **Backups** is **Degraded** after 26 hours without a backup, **Down** after 50.
- **Email** is **Degraded** when an email has waited more than 15 minutes or failed 3 times.

## Post an incident

Post an incident when students are affected, even if the status page already shows it: they
read your words, not the numbers.

1. On the **Status** page, under **Post an incident**, enter a **Title** students understand,
   such as "Builds are slow in Cameroon".
2. Choose the **Impact**: **Degraded** or **Down**.
3. Tick the affected **Regions**. Tick none if the whole platform is affected.
4. In **First message**, say what students notice and what you're doing.
5. Select **Post incident**.

The incident appears at the top of the public status page at once, and the affected regions
show your impact even if every check passes. Students with apps in those regions see a banner
in the dashboard. No email is sent.

## Update and resolve an incident

1. Find the incident in **Incidents and maintenance**.
2. Choose a **Status**: **Investigating**, **Identified**, **Monitoring** or **Resolved**. The
   field starts on the incident's current status.
3. Write a **Message**, then select **Post update**.

**Resolved** ends the incident: the banner disappears, and the incident moves to the status
page's **Past incidents** for 14 days. A resolved incident can't be updated again.

## Plan a maintenance

1. Under **Plan a maintenance**, enter a **Title**, such as "Database upgrade".
2. Enter **Starts (UTC)** and **Ends (UTC)**. Under each field, the panel shows the same time in
   your own time zone.
3. Tick the affected **Regions**, or none for the whole platform.
4. In **Message**, say what stops working and for how long.
5. Select **Plan maintenance**.

Students with apps in those regions see a banner from a day before it starts. While it is in
progress, the regions' parts that fail show **Maintenance** instead of **Degraded** or **Down**.
Post **In progress** when you start and **Completed** when you're done; **Completed** ends it.

| Message | Cause | Fix |
|---|---|---|
| "a maintenance needs a start and a later end" | A time is missing, or the end is before the start. | Enter both times, the end after the start. |
| "unknown region in …" | A region was removed meanwhile. | Reload the page and tick the regions again. |
| "this incident is already over" | It was resolved, maybe by another admin. | Post a new incident if the problem is back. |

## With the admin API

`GET /v1/admin/status` returns the same diagnostics. `GET /v1/admin/incidents`,
`POST /v1/admin/incidents` and `POST /v1/admin/incidents/{id}/updates` manage incidents. See
[Admin API](api.md).

## Related

- [Check the platform's status](../user/platform-status.md), what students see
- [Regions and servers](regions-and-servers.md)
