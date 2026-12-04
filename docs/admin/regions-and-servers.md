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

1. In the **Regions and servers** card, find the region.
2. Select **Close to new apps**.

The region disappears from the students' **Region** field. Its apps keep running, and their
owners can still deploy, restart and manage them. Select **Open** to take new apps again.

## Drain a server

1. In the **Regions and servers** card, find the server.
2. Select **Drain**.

New apps in its region go to its other servers. When a region has no active server left, the
region is no longer offered, and creating an app there fails with "no server accepts new apps in
this region right now; choose another region or try again later". The server's apps keep
running. Select **Activate** to send it new apps again.

Apps can't be moved between servers yet.

## With the admin API

The same actions are available with an admin API token: `GET /v1/admin/nodes`,
`PUT /v1/admin/regions/{name}` and `PUT /v1/admin/nodes/{name}`. See [Admin API](api.md).

## Related

- [Admin overview](overview.md)
- [Choose a region](../user/choose-a-region.md), what students see
