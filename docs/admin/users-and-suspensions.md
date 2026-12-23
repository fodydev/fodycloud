# Users and suspensions

This page shows how to find an account, and how to suspend and reinstate one.

## Find a user

The **Users** page of the admin panel (the first one) lists the accounts, newest first, 50 per
page, with:

- its plan and the plan's end date;
- its number of apps and when it joined;
- labels: **admin**, **suspended**, **unverified** (email not confirmed yet).

1. Type part of the email in **Search by email**, then select **Search**. The page shows how many
   accounts match; **Previous** and **Next** move between pages, and **Clear** shows every account again.
2. Select **Manage** next to the account. Its panel opens above the list, with its plan and the
   forms to change it, to suspend the account or to reinstate it. **Close** goes back to the list.

## Suspend an account

Suspend an account that breaks the [Acceptable-use policy](../legal/acceptable-use.md):
cryptocurrency mining, attacks on other systems, illegal content, or repeated abuse.

1. On the **Users** page, select **Manage** next to the account.
2. Under **Suspend**, enter a **Reason**. The reason is sent to the user, so write it for
   them, for example `Cryptocurrency mining in app "tools" (abuse flag of 18 November)`.
3. Select **Suspend user**. In the **Suspend this user?** window, type the email again, then
   select **Suspend user**.

What happens immediately:

- all the user's apps are stopped;
- the user is signed out everywhere and all their API tokens are revoked;
- the user can no longer sign in, with a password or with GitHub, GitLab or Codeberg;
- the user receives an email titled **Your FodyCloud account has been suspended**, with your
  reason.

Admin accounts can't be suspended.

## Reinstate an account

1. On the **Users** page, select **Manage** next to the account.
2. Select **Reinstate**.

The user can sign in again. **Their apps stay stopped** until they start them, and they need to
create new API tokens.

## Ban a repository instead

When the problem is a specific project rather than a person (for example a known phishing kit),
[ban the repository](abuse-and-bans.md#ban-a-repository): nobody can deploy it, whatever the
account.

## Related

- [Abuse and repository bans](abuse-and-bans.md)
- [Admin API](api.md)
