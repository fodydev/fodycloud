# Plans and limits

Every account has a **plan** that sets how many apps you can run and how much memory and CPU
they share. This page lists the plans and the limits that apply to everyone.

## Plans

Every new account starts on the **free** plan.

<!-- fodycloud:plans -->
| Plan | Apps | Memory for all apps | Largest app | Disk per app | Custom domains per app | Idle sleep | Stopped when unused | Bandwidth per app and month | Volume | PostgreSQL | Valkey cache |
|---|---|---|---|---|---|---|---|---|---|---|---|
| free | 2 | 512 MB | 512 MB, 0.5 vCPU | 1 GB | 0 | after 30 min | after 30 days | 10 GB | no | 100 MB, 5 connections | 32 MB |
| student | 5 | 2 GB | 1 GB, 1 vCPU | 5 GB | 2 | after 180 min | after 90 days | 50 GB | 1 GB | 1 GB, 20 connections | 128 MB |
| research | 10 | 8 GB | 4 GB, 2 vCPU | 20 GB | 5 | never | after 90 days | 200 GB | 5 GB | 5 GB, 50 connections | 512 MB |

Your current plan, its limits and its end date are on the **Account & API** page.

## Get another plan

There is no online payment yet. You get a bigger plan in one of these ways:

- **With your school email or a partner code**, if your school or a partner of FodyCloud gives
  one: see [Get the student plan](get-the-student-plan.md).
- **From the FodyCloud team:** contact them, for example for a research plan.

A plan can have an end date.

- **A week before the end date**, you receive a reminder email, and another one the day before.
- **When the plan ends**, your account goes back to the free plan automatically. Your apps get
  the free plan's resources. If you have more apps than the free plan allows, the extra apps are
  **stopped, never deleted**: start them again after you get a bigger plan, or delete others.

## What the limits mean

- **Memory for all apps:** your apps that aren't stopped share this memory. Each app has a
  **size**, up to the **Largest app**, and a share of CPU that follows its size: an app half
  the largest size gets half its CPU. Sleeping apps keep their share. See
  [Choose your app's size](choose-app-size.md).
- **CPU:** the share of a processor your app can use. A small website or API needs very little;
  a long computation will be slowed down to the limit.
- **Memory:** if your app uses more, it is stopped and restarted. Reduce memory use, for
  example by loading large files lazily.
- **Disk:** space for files your app writes while running. Files written by your app are
  **lost when it is redeployed**, except in its volume.
- **Volume:** the size of the folder `/data`, whose files are kept across deployments. See
  [Keep your app's files](storage.md).
- **PostgreSQL, Valkey cache:** the size of each app's database and how many connections it may
  open, and the memory of its cache. See [Databases for your app](databases.md).

## Idle sleep

On plans with idle sleep, an app that receives no visits for the time shown is put to sleep to
free resources. The next visitor sees a **Waking up…** page for a few seconds, then your app
loads normally.

To avoid the delay, use a plan without idle sleep.

## Unused apps

On plans with a "Stopped when unused" delay, an app that has had **no visits and no
deployments** for that long is stopped, to free resources for other students:

1. You receive an email titled **Your FodyCloud app … will be stopped on …**, and your app's
   page shows the date.
2. To keep the app, visit it or deploy it again before that date. The warning disappears within
   a minute.
3. Otherwise the app is stopped on that date, and you receive a second email.

**A stopped app is never deleted.** Start it again from its page whenever you need it.

## Bandwidth

**Bandwidth** is what your app sends to its visitors: pages, images, files, API answers. On
plans with a monthly bandwidth, each app may send that much in a calendar month (UTC), counted
from the 1st:

1. At **80%**, you receive an email titled **Your FodyCloud app … used 80% of its monthly
   bandwidth**.
2. At **100%**, you receive an email titled **Your FodyCloud app … used its monthly bandwidth**,
   and the FodyCloud team is told. They may contact you.

**Your app keeps running**: it is never stopped for its bandwidth. Your app's **Overview** tab
shows **Bandwidth this month**, with the share of the plan's bandwidth used. Large files
(videos, archives, big images) are the usual cause: host them elsewhere if you can.

## Watch your app's resources

Your app's **Overview** tab has a **Metrics** card with its CPU, memory and requests, per minute over the
last 24 hours, or per hour over 7 or 30 days. The dashed line is your plan's limit.

- Memory close to the limit: your app may be stopped and restarted when it goes over.
- CPU at the limit for a long time: your app is slowed down, and on the free plan it may be
  stopped (see Fair use below).

## Fair use

FodyCloud is shared by many students, so these limits apply to everyone:

| Limit | Value |
|---|---|
| Builds | 20 per hour per account |
| Build duration | 15 minutes |
| Repository size | 500 MB |
| API and AI-agent requests | 120 per minute per account |
| Outgoing email (port 25) | blocked: use an email service's API instead |

An app that uses all its CPU for a long time (30 minutes by default) is reported to the FodyCloud
team. On the free plan, an app reported twice within 24 hours is stopped, and you receive an
email. Cryptocurrency mining and attacks on other systems are forbidden and lead to suspension.

## Related

- [Account and security](account-and-security.md)
- [Use your own domain](custom-domains.md)
