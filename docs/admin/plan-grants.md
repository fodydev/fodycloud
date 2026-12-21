# Plan grants

A plan grant gives a plan to students without assigning it to each account by hand. There are
two kinds:

- **School email domain:** every account that confirms an email at the domain, or at one of
  its subdomains, gets the plan. Use it for a partner school.
- **Partner code:** whoever redeems the code on their **Account & API** page gets the plan.
  Use it for a club, an event, or a school whose students don't have their own addresses.

This page shows how to create, follow and disable grants. You need an admin account.

## How a grant applies

- It only applies to an account on the **free** plan. It never replaces a plan an admin
  assigned, and it never extends one.
- The plan ends on the grant's **Plan ends on** date, the same for every account it gave the
  plan to. Reminders and the return to free work as for a plan you assign
  ([Plans](plans.md#end-dates-and-reminders)).
- A school domain applies when an email is proven: a confirmed sign-up, a confirmed change of
  email, a password reset (its link proves the address too), a sign-up with GitHub, GitLab or
  Codeberg with a verified email, and accounts the operator creates. Accounts that confirmed
  their address before the grant existed don't get it: give them a code, or assign the plan.
- The most specific domain wins: a grant for `lab.university.example` applies before one for
  `university.example`.
- Each use counts toward **Uses at most**; the count holds even when many students redeem at
  the same moment.
- Every plan a grant gives is in the audit log, with the note `school domain … (grant #N)` or
  `partner code ABCD… (grant #N)`, and no admin.

School domains need email delivery, so that students prove they own their address. Without it,
only codes are offered. Addresses anyone can get (`gmail.com`, `outlook.com`…) are refused.

## Create a grant

1. On the **Platform** page of the admin panel, find **Plan grants**.
2. Fill in the form:
   - **Kind:** **Partner code** or **School email domain**.
   - **School domain:** for a domain grant, for example `university.example`.
   - **Plan:** the plan to give.
   - **Plan ends on:** the last day of the plan, at the end of that day (UTC), for example the
     end of the school year.
   - **Uses at most:** how many accounts may get the plan. Leave it empty for no limit.
   - **Note:** who it's for, for example `Partner school, class of 2027`.
3. Select **Create grant**.

**Result:** for a domain, the message "Grant created: accounts that confirm an address at
university.example get the student plan." appears. For a code, the page shows the new code
once: **copy it now**. Only its first four characters are kept to recognise it in the list;
FodyCloud can't show it again.

Only one active grant per domain: disable the current one to change its plan or date.

## Follow and disable grants

The **Plan grants** list shows each grant, its plan, its end date and its uses. Select
**Disable** to stop a grant: no more accounts get its plan, and the plans it already gave keep
their end date. To end those plans earlier, assign **free** to each account
([Plans](plans.md#revoke-a-plan)).

## With the admin API

| Method | Path | Body | Does |
|---|---|---|---|
| `GET` | `/v1/admin/grants` | | Lists the grants. |
| `POST` | `/v1/admin/grants` | `{"kind": "code", "plan": "student", "valid_until": "2027-06-30T23:59:59Z", "max_uses": 40, "note": "…"}` | Creates a grant. For a domain, `"kind": "domain"` and `"domain": "university.example"`. The answer holds a new code in `code`, only this once. |
| `DELETE` | `/v1/admin/grants/{id}` | | Disables a grant. |

See [Admin API](api.md) for tokens.

## Related

- [Plans](plans.md)
- What students see: [Get the student plan](../user/get-the-student-plan.md)
