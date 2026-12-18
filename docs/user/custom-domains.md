# Use your own domain

Every app gets an address like `https://my-app.apps.fodycloud.example`. This page shows how to
also serve it on a domain you own, such as `www.my-portfolio.com`.

**You need:**

- a plan that includes custom domains: the free plan doesn't, and each plan sets how many each
  app may have (see [Plans and limits](plans-and-limits.md));
- a domain name, and access to its DNS settings at your registrar or DNS provider.

## 1. Add the domain to your app

1. Open your app's page and find the **Custom domains** card.
2. Type the domain, for example `www.my-portfolio.com`, and select **Add domain**.

The dashboard shows the DNS record to create.

## 2. Create the DNS record

At your DNS provider, create **one** of these records:

| Your domain | Record type | Name | Value |
|---|---|---|---|
| A subdomain, such as `www.my-portfolio.com` | `CNAME` | `www` | `my-app.apps.fodycloud.example` |
| The bare domain, such as `my-portfolio.com` | `A` | `@` | the IP address shown in the dashboard |

Replace `my-app` with your app's name. A `CNAME` is better when you can use one: it keeps
working if FodyCloud's address changes.

DNS changes can take from a few minutes to a few hours to spread.

## 3. Check the domain

In the **Custom domains** card, select **Check DNS** next to your domain.

- When the record is found, the domain is verified and serves your app within a few seconds,
  with no restart. The card shows **HTTPS pending** next to it.
- When it isn't found yet, nothing changes: wait a little and check again.

Your app stays reachable at its FodyCloud address too.

## 4. Wait for HTTPS

FodyCloud then requests the domain's certificate from Let's Encrypt, usually within a few
minutes. Meanwhile:

- your app answers at `http://` followed by your domain, for example
  `http://www.my-portfolio.com`; browsers mark the page **Not secure**;
- `https://` shows a certificate warning, so don't share that link yet.

When the certificate is issued, the card shows **HTTPS**, you get an email "HTTPS is ready
for …", and visitors who open `http://` are sent to `https://`.

Select **Check status** to see why HTTPS is still pending and when FodyCloud tries again.
Let's Encrypt limits how many certificates it issues each week, so on a busy day the request
waits in a queue: there's nothing to do, it's retried automatically.

Some browsers only open certain domains over HTTPS, such as `.dev`, `.app` and `.page`
domains, or a domain that served HTTPS before with a header that requires it. On those, the
`http://` address doesn't work while HTTPS is pending: use your app's FodyCloud address
meanwhile.

## Rules

- Each domain can belong to only one app.
- Each app can have as many custom domains as your plan allows (for example 5 on the student
  plan). The **Custom domains** card shows how many you use.
- Addresses under `fodycloud.example` itself can't be added as custom domains.

## Remove a domain

1. In the **Custom domains** card, select **Remove** next to the domain, then **Remove domain**
   in the window that opens.
2. Delete the DNS record at your DNS provider, unless you point it somewhere else.

The domain stops serving your app within a few seconds, with no restart. It can then be added
to another app.

## Troubleshooting

| Message | Cause and fix |
|---|---|
| custom domains are not included in the free plan | Your plan doesn't include custom domains. Ask the FodyCloud team for a plan that does. |
| the student plan allows 5 custom domains per app; remove one first | The app has reached your plan's limit. Remove a domain you no longer use. |
| invalid hostname | Type only the domain, without `https://` or a path: `www.my-portfolio.com`. |
| www.my-portfolio.com is already attached to an app | Another app uses this domain. |
| The browser warns about the certificate | HTTPS is still pending. Select **Check status** to see why. Visitors can use `http://` meanwhile, except on domains whose browsers require HTTPS (see [step 4](#4-wait-for-https)). |
| Waiting for the certificate authority's rate limit; FodyCloud asks again automatically. | Let's Encrypt's weekly limit is reached. The request is retried at the time shown, with nothing to do. |
| The last request failed: www.my-portfolio.com doesn't point to FodyCloud any more: check its DNS record | The DNS record was changed or removed after verification. Create it again as in [step 2](#2-create-the-dns-record). FodyCloud tries again on its own. |
| The last request failed: … | Let's Encrypt couldn't check the domain, often because of a DNS record that points elsewhere, such as an `AAAA` (IPv6) record. Remove records that don't point to FodyCloud. FodyCloud tries again after 5 minutes, then less often. |
