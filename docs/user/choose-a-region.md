# Choose a region

Some FodyCloud platforms run servers in several places, called **regions**, such as Europe or
Cameroon. This page explains how to choose the region of a new app.

**You need:** a FodyCloud account. If the **New app** form has no **Region** field, the
platform has a single region and there is nothing to choose.

## Why the region matters

Your app, its files, its database and its cache all run on a server in the region you choose.
Visitors reach that server directly, so an app close to its visitors loads faster. For example,
a site for students in Yaoundé is faster in a Cameroon region than in Europe.

You can move an app to another region later, with its files and database; it stops for a
moment while they are copied. See [Move an app to another region](move-an-app.md).

## Choose the region of a new app

1. On the **Apps** page, fill in the **New app** form.
2. In **Region**, pick where the app should run.

   The dashboard measures how fast each region answers your browser and selects the closest
   one. Each region in the list shows its time, for example "Cameroon · 40 ms (closest)", and
   below the field the dashboard writes "Closest to you: Cameroon". Keep it
   if your visitors are near you; otherwise pick the region closest to *them*.
3. Select **Analyse repository**.

The app's page shows its **Region**, and so does the apps list.

## If a region is missing or refused

| Message or situation | Cause | What to do |
|---|---|---|
| A region isn't in the list | It isn't taking new apps right now (full, or under maintenance). Apps already there keep running. | Choose another region, or try again later. |
| "no server accepts new apps in this region right now; choose another region or try again later" | Every server of that region is full or under maintenance. | Choose another region, or try again later. |
| "the region "…" doesn't accept new apps" | The region was closed to new apps after the page loaded. | Reload the page and choose another region. |

## With the API or an AI assistant

- The API lists the regions with `GET /v1/regions` and takes a `region` when you create an app;
  see the [API reference](../developer/api-reference.md#get-regions).
- AI assistants use the `list_regions` tool and ask you which region to use; see
  [AI assistants (MCP)](../developer/mcp.md).
