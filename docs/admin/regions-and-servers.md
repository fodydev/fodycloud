# Regions and servers

On a platform with servers in several places, students choose a **region** for each app, and
FodyCloud picks the **server** in that region with the fewest running apps. This page shows how
to stop new apps going to a region or a server, for example before maintenance or when a server
is full.

**You need:** an admin account, on a platform with more than one server. With a single server,
the admin panel has no **Regions and servers** card.

## See the regions and servers

The **Regions and servers** card of the admin panel lists:

- each region, with its name and whether it takes new apps (**open** or **closed**);
- each server, with its region, IP address, number of apps, the version of its agent and when it
  was last heard from. A server not heard from for 2 minutes shows **unreachable**: its apps keep
  serving visitors, but deploys, logs and other operations on them fail until it is back. Tell
  the platform's operator.

## Close a region to new apps

1. In the **Regions and servers** card, find the region. On a platform with several servers,
   the card is at the top of the admin panel.
2. Select **Close to new apps**, then **Close region** in the window that opens.

The region disappears from the students' **Region** field. Its apps keep running, and their
owners can still deploy, restart and manage them. Select **Open** to take new apps again.

## Drain a server

1. In the **Regions and servers** card, find the server.
2. Select **Drain**, then **Drain server** in the window that opens. For the control plane's own
   server, type its name first.

New apps in its region go to its other servers. When a region has no active server left, the
region is no longer offered, and creating an app there fails with "no server accepts new apps in
this region right now; choose another region or try again later". The server's apps keep
running. Select **Activate** to send it new apps again.

The platform can be set to keep the control plane's own server free of apps. That server is then
always drained, and **Activate** fails with "this server is kept free of students' apps by the
platform's settings". Move its remaining apps to the other servers.

To empty a drained server, move its apps: under the server's row, **Apps still on *server***
lists each app with a server to choose and a **Move** button. Select **Move**, then
**Move the app** in the window that opens. The move works as described below.

## Move an app

You move any app to any active server, also in a closed region or in the same region (to empty
a drained server). Students move their own apps to another open region themselves, from the
app's **Region** card.

1. In the **Regions and servers** card, under **Move an app**, enter the app's name (the field
   suggests the names as you type).
2. Choose the server, then select **Move app**. Each server shows its region and number of apps.
3. In the **Move this app?** window, type the app's name again, then select **Move the app**.

The app is built on that server from the commit it runs, while the old server keeps serving it.
Then its address points to the new server, it stops (only if it has files or a database), its
files and database are copied through the main server (from a few minutes to over an hour
per GB, depending on the links between the servers; about 100 minutes per GB at 170 KB/s), and it starts on
the new server once every server's DNS has the new address; its certificate is already there
(the platform's wildcard, and its custom domains'). Its cache starts empty. The old server is emptied
afterwards. If a step fails, the app starts again on its old
server and the new one is emptied.

A stopped app, including every app of a suspended account, moves stopped: its data is copied
and it doesn't start on the new server. An account suspended during a move gets its app stopped
on the new server once the move ends. An app moves one move at a time: a second request, from
you or its owner, is refused until the first ends. A server that was unreachable meanwhile is emptied within a
few minutes of coming back.

The app's owner gets an email when you start the move (the terms promise it), and sees it in
the app's **Deployments**, with its log. If one of their custom domains points to the app with
an A record, they must change it: tell them.

| Message | Cause | Fix |
|---|---|---|
| "the app already runs on …" | You chose the app's own server. | Choose another server. |
| "the server … is draining: it takes no apps" | The target server is drained. | Activate it, or choose another server. |
| "this server is kept free of students' apps by the platform's settings" | You tried to activate the control plane's server, which the platform keeps free of apps. | Choose another server. The operator can change that setting. |
| "wait for the app's current deployment to finish, then move it" | A build or restart is queued or running. | Wait, then move it again. |
| "the apps DNS of … hasn't been updated for over 2m (its agent can't reach the control plane): try again once it can" | Every server answers DNS for the apps, from its copy of the list the main server keeps. The named server's agent hasn't fetched it for over 2 minutes, so it would keep sending the app's visitors to the old server. Checked before the app stops. | Fix that server's connection to the main server (**Status** page), then move the app again. |
| "the apps DNS of … didn't get the app's new address within 5m (its agent can't reach the control plane)" | The same, during the move: the app starts again on its old server. | The same. |

## Backups of each server

Each server backs up its own apps every night (their databases and files), to its own encrypted
storage; the main server also backs up the platform's database. The **Status** page shows each
server's last backup, marked **off-site** when it was also copied to the off-site storage, or
**this server only**. A server that fails its backup emails the admins, with its name in the
subject. Restoring a student's data is done by the operator, on the server the app ran on at
that date.

## With the admin API

The same actions are available with an admin API token: `GET /v1/admin/nodes`,
`PUT /v1/admin/regions/{name}`, `PUT /v1/admin/nodes/{name}` and
`POST /v1/admin/apps/{name}/move`. See [Admin API](api.md).

## Related

- [Admin overview](overview.md)
- [Choose a region](../user/choose-a-region.md), what students see
