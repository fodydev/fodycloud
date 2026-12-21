# Choose your app's size

Give each app the memory it needs, so that your plan's memory goes where it's useful. You need
an app on FodyCloud.

## How sizes work

- Your plan gives your apps a **memory total** that they share, and a **largest app** size. See
  the table in [Plans and limits](plans-and-limits.md#plans).
- Each app has a **size**: its memory, from 128 MB up to your plan's largest app. Its **CPU**
  follows: an app half the largest size gets half its CPU.
- Every app that isn't stopped holds its size, including sleeping apps and apps waiting for
  review. A **stopped** app holds nothing.
- A new app gets the largest size that fits in what your other apps leave.

For example, on a plan with 2 GB for all apps and 1 GB for the largest, you can run two apps of
1 GB, or one of 1 GB and four of 256 MB.

## Change an app's size

1. Open your app in the dashboard, then the **Settings** tab.
2. In the **Size** card, choose a size. Sizes that don't fit beside your other apps are marked
   **(doesn't fit)**.
3. Select **Save**.

You see **Size saved: 512 MB of memory and 0.5 vCPU.** A running app gets the new size at once,
without a restart. If it uses more memory than the new size, it may be restarted.

## Choose a size

- A static website or a small API usually runs well in **128 MB** or **256 MB**.
- Python, Node.js and PHP apps often need **256 MB** to **512 MB**.
- Java apps (Spring Boot) need at least **512 MB**.

Watch the app's memory in the **Metrics** card of its **Overview** tab: if it stays close to the
limit, the app may be stopped and restarted. Give it a bigger size.

## Errors

| Message | Cause | Fix |
|---|---|---|
| your apps use 1.5 GB of the student plan's 2 GB of memory, and this app needs 1 GB; make an app smaller or stop one | Your apps that aren't stopped already hold most of your plan's memory. | Make another app smaller, or stop or delete an app you don't use. |
| the size must be one of 128m, 256m, 512m, 1g on the student plan | The size isn't one your plan offers (from the API or an AI assistant). | Use one of the sizes listed in the message. |
| the student plan allows 5 running apps; stop one first | You already run as many apps as your plan allows. | Stop or delete an app. |

## Related

- [Plans and limits](plans-and-limits.md)
- [Logs and troubleshooting](logs-and-troubleshooting.md)
