# Plans

Plans set how many apps a student can run and how many resources each app gets. There is no
online payment: admins assign plans by hand, for example after a payment by mobile money or
for a research project, or create [plan grants](plan-grants.md) that give a plan to a school's
students or to whoever has a partner code. This page shows how to assign a plan.

## The plans

<!-- fodycloud:plans -->
| Plan | Apps | Memory for all apps | Largest app | Disk per app | Custom domains per app | Idle sleep | Stopped when unused | Bandwidth per app and month | Volume | PostgreSQL | Valkey cache |
|---|---|---|---|---|---|---|---|---|---|---|---|
| free | 2 | 512 MB | 512 MB, 0.5 vCPU | 1 GB | 0 | after 30 min | after 30 days | 10 GB | no | 100 MB, 5 connections | 32 MB |
| student | 5 | 2 GB | 1 GB, 1 vCPU | 5 GB | 2 | after 180 min | after 90 days | 50 GB | 1 GB | 1 GB, 20 connections | 128 MB |
| research | 10 | 8 GB | 4 GB, 2 vCPU | 20 GB | 5 | never | after 90 days | 200 GB | 5 GB | 5 GB, 50 connections | 512 MB |

Every account starts on **free**. The limits are set when the platform is installed (the
`plans` setting of the OpenTofu configuration).

A student's apps that aren't stopped share the plan's **memory for all apps**. Each app has a
size, up to the **largest app**, that the student chooses (its CPU share follows). When you give
a smaller plan, sizes above its largest app shrink to it, and the newest apps that no longer
fit are stopped, never deleted.

## Assign a plan

1. On the **Users** page of the admin panel, select **Manage** next to the account. Its panel opens
   above the list, with its current plan and end date filled in. (To type the email instead, open
   **Assign a plan, suspend or reinstate by email**.)
2. Under **Assign a plan**, fill in the form:
   - **Plan:** the plan to give.
   - **Valid until:** the last day of the plan. Leave it empty for a plan without an end date.
   - **Note:** why you assign it, for example `paid by MoMo, ref 4F21`. It is kept in the audit
     log.
3. Select **Save plan**.

The plan applies **immediately**: running apps get the new CPU and memory limits within
seconds, without a restart. The disk limit applies at the app's next deployment.

## End dates and reminders

- Seven days before the end date, the student receives an email, and another one the day
  before.
- On the end date, the account goes back to **free** automatically (checked every 10 minutes),
  and the student receives an email.
- If the student has more running apps than the free plan allows, the extra apps are
  **stopped, never deleted**. The student can delete some or ask for a plan again, then start
  them.

To extend a plan, assign it again with a later **Valid until** date.

## Revoke a plan

To put an account back on free before its end date, assign the **free** plan to it in
**Assign a plan**, with a note explaining why.

## Related

- [Plan grants](plan-grants.md): give a plan by school email domain or partner code
- [Admin API](api.md): assign plans automatically
- What students see: [Plans and limits](../user/plans-and-limits.md)
