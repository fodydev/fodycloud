# Move an app to another region

You can move an app to another region, for example closer to its visitors. Its files and its
database move with it. This page explains how, and what your visitors notice.

**You need:** an app that has been deployed at least once, on a platform with several regions.
If the app's **Advanced** tab has no **Region** card, there is no other region to move to.

## What happens during a move

1. FodyCloud builds your app in the new region from the commit it runs now. Meanwhile, the app
   keeps running in its current region.
2. Its address starts pointing to the new region. If the app has files (`/data`) or a database,
   it stops, and they are copied to the new region; this takes from a few minutes to over an hour per GB,
   depending on the distance between the regions. While it is
   stopped, visitors see a page that says the app is moving. An app with neither keeps running
   in its current region meanwhile, but only visitors whose address hasn't updated yet reach it:
   the others see the page that says the app is moving until step 3 ends.
3. The app starts in the new region, with the usual checks (and your health check, if you set
   one), once its address points there everywhere: at least a minute and a half after step 2,
   so plan for at least that much time offline. Its address stays the same.

The cache (Valkey) starts empty, like after a restart. Environment variables, custom domains and
the database's connection details don't change.

A **stopped** app moves stopped: its files and database are copied, and it stays stopped in the
new region until you select **Start**. Its first start there takes a little longer, like a
restart.

If any step fails, the app keeps running in its current region, with its data, and the
deployment shows the error.

## Move an app

1. Open the app's page and select **Move** next to its **Region**, or open the **Advanced** tab.
   Its **Region** card lists what happens, with the size of the files and database to copy.
2. Choose the new region, then select **Move app**.
3. In the **Move this app?** window, type the app's name, then select **Move the app**.

   A **Moving to Cameroon** card (for example) appears at the top of every tab of the app's page, with the
   app's status **moving**. Its steps show where the move is: **Waiting to start**,
   **Rebuilding in Cameroon**, then **Copying data and starting**. The page updates by itself;
   select **Follow the move's log** to see the details. Until the move ends, **Deploy latest**,
   **Restart** and the app's other actions are hidden.

   When the move ends, the card disappears and the app's **Region** shows the new region.

An app can move once an hour. Until then, the **Region** card of the **Advanced** tab shows when you can move it again
instead of the form.

## Custom domains

- A domain that points to the app with a **CNAME** record (such as `www.example.com`) follows
  the app on its own.
- A domain that points to it with an **A** record (such as `example.com`) still points to the
  old region. After the move, select **Check DNS** next to the domain: it shows the new address.
  Change the A record at your DNS provider to that address.

## If the move is refused or fails

| Message | Cause | What to do |
|---|---|---|
| "deploy the app before moving it" | The app has never been deployed, or you haven't confirmed its stack. | Deploy it first. |
| "wait for the app's current deployment to finish, then move it" | A build or restart is queued or running. | Wait until it ends, then move the app. |
| "the app is moving to another region: wait for the move to finish" | You tried to stop, start, restart or roll back the app, add or delete storage, or delete the app, during a move. | Wait until the move ends. |
| "an app can move once an hour: try again in …" | The app moved less than an hour ago. | Wait, then try again. |
| "the region "…" doesn't accept new apps" | The region was closed to new apps. | Choose another region. |
| "the commit the app runs is no longer in the repository: deploy the app again, then move it" | The branch was rewritten (force-pushed) since the last deployment. | Deploy the app, then move it. |
| "the apps DNS of … hasn't been updated for over 2m (its agent can't reach the control plane): try again once it can" | One of the platform's servers can't be reached, so it would keep sending visitors to the old region. The app stays where it was. | Try again later. |
| "the apps DNS of … didn't get the app's new address within 5m (its agent can't reach the control plane)" | The same, noticed during the move. The app starts again in its current region. | Try again later. |

## With the API or an AI assistant

- `POST /v1/apps/{name}/move` with the new `region`; see the
  [API reference](../developer/api-reference.md#post-appsnamemove).
- AI assistants use the `move_app` tool, after asking you; see
  [AI assistants (MCP)](../developer/mcp.md).

## Related

- [Choose a region](choose-a-region.md)
- [Storage and databases](storage.md)
- [Custom domains](custom-domains.md)
