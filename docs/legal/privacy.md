# Privacy policy

**Effective date:** %EFFECTIVE_DATE% · **Version:** %LEGAL_VERSION%

This policy explains what personal data **%OPERATOR_NAME%** ("we") collects when you use
FodyCloud at `fodycloud.example`, why, how long we keep it, and your rights. Contact:
**%OPERATOR_EMAIL%**.

## What we collect

| Data | Why |
|---|---|
| Your email address | Your account: sign-in, confirmation and password-reset emails, notices about your apps and plan, and changes to these policies. Its domain also decides whether your school gives you a plan. |
| Your password, **only as a one-way hash** (bcrypt) | Checking your password at sign-in. We can't read it. |
| Session cookies and API tokens, stored as hashes | Keeping you signed in; letting your scripts and assistants act for you. |
| If you log in with GitHub, GitLab or Codeberg (when this platform offers it): that account's ID, username and verified email address | Letting you log in with that account. We don't keep that site's access key and don't access your repositories or other data there. |
| Your apps: repository address, settings, environment variables, build logs, runtime logs | Building and running your apps, and showing you their logs. |
| What your apps store in their persistent volume, database and cache (it may include personal data of your app's users) | Running your apps and backing up their data. You are responsible for that data; we process it only for you. |
| Your apps' metrics: CPU, memory, number of requests, amount of data sent | Showing them to you, enforcing plan limits, detecting abuse. |
| Platform logs: the changes you make through the dashboard, the API or an agent (address without its query, time, result, your account number, and what changed: an app created or deleted, a deployment, a plan), failed sign-ins (email address and IP address), why a session or token was refused, and requests that failed or were slow, to the platform or to your apps (address without its query, IP address, time, result) | Security and troubleshooting. They never hold your password, your tokens or your environment variables. |
| IP addresses of requests to the platform and to your apps | Security (rate limits, abuse detection) and troubleshooting. |
| Your plan and its history (including the school domain or partner code that gave it); the date you accepted these policies | Running the service and keeping records of our agreements. |

We don't sell your data, we don't show ads, and we don't use your data for profiling. The code
of your apps comes from public repositories: it is public by definition.

The public status page (when the platform has one) shows whether each region works, and
incidents: no personal data and no app names. Notices about incidents appear in the dashboards
of students with apps in the regions concerned.

Your apps' visitors are your responsibility: if your app collects their personal data, you must
inform them and protect it.

## Cookies

The platform uses only cookies needed to work: a session cookie that keeps you signed in, a
cookie that tells the home page you are signed in, and, while you log in or sign up with GitHub,
GitLab or Codeberg, short-lived cookies (at most 15 minutes) that tie that site's answer to your
browser. There are no analytics or advertising cookies.

## How long we keep it

| Data | Kept |
|---|---|
| Account data | As long as your account exists; deleted on request. |
| A sign-up with GitHub, GitLab or Codeberg that you didn't finish | Under 30 minutes. |
| Metrics | 7 days per minute, 30 days per hour. |
| Your apps, their settings and build logs | As long as the app exists; deleted with it. |
| Your apps' volumes and databases | As long as you keep them; deleted with them or with the app. |
| Your apps' caches | In memory only; emptied when the cache restarts. |
| Your apps' runtime logs | Rotated by size (a few megabytes per app), so they are overwritten after a short time. The last 200 lines a version printed before a deploy replaced it are kept for the app's last 3 versions, and deleted with the app. |
| Platform logs | %LOG_RETENTION_DAYS% days, then deleted (sooner when they reach their size limit). |
| Backups (the platform's database, your apps' databases and volumes) | Up to 6 months, encrypted, then overwritten. |

## Where it is stored and who processes it

Your data is stored on servers located in **%OPERATOR_DATA_LOCATION%**. When the platform
offers several regions, each app, with its files, database and cache, runs on a server in the
region you choose for it. To suggest the closest region, the dashboard times a few empty
requests from your browser to each region; the timings stay in your browser, and the requests
are handled like any other visit. When an app moves to another region (at your request, or by
our team, for example to empty a server under maintenance), its files and database are copied
over an encrypted connection through our main server, which keeps no copy, and then deleted
from the old server; its backups there are deleted when their retention ends. Each region's server
backs up the apps it runs, encrypted, to the backup storage we chose for that region, which may
be in another country. We use providers to run
the service, bound by confidentiality: our hosting provider, our email provider (to send you
emails), and our backup storage provider (encrypted backups they can't read). We disclose data to
authorities only when the law requires it.

## Security

Passwords and tokens are stored only as hashes; your apps' environment variables and the
passwords of their databases are stored encrypted; connections are encrypted (HTTPS); apps run
isolated from each other and from the platform; backups are encrypted. No system is perfectly
secure: if a breach affects your data, we will tell you as the law requires.

## Your rights

You can **correct** your email address and **delete** your account and its data yourself, on the
dashboard's **Account & API** page. You can also ask to **access**, **export** or **delete** your
personal data, or object to how we use it, by writing to %OPERATOR_EMAIL%. We answer within 30
days. You may also complain to
the data protection authority of %OPERATOR_COUNTRY%.

## Changes

We will announce significant changes to this policy by email and in the dashboard at least 30
days before they apply, and list them on the [What changed](changes.md) page. Until then, the
earlier version applies.
