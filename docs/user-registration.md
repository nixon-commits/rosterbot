# User registration

How a person gets an account on the rosterbot dashboard.

Passkeys are the only login method. There is no password to set, no password to
reset, and no email verification — which means the whole flow is: an admin mints
a link, hands it over, and the person enrolls a passkey with it.

> **Status.** The full tenancy is live in production: per-user state
> (rosterbot-crq.11), self-serve Fantrax connect (rosterbot-crq.12), per-tenant
> job fan-out, and the admin Tenants tab. Onboarding someone gives them their
> own bot, propose-only until they enable writes.

## The model

```
admin mints an invite  ──▶  hands the token over  ──▶  user enrolls a passkey
   rosterbot invite          out-of-band (text/DM)      in their browser
```

Three properties are worth understanding before using it, because each one
shapes what you can and cannot do afterwards.

**The token is shown once and is not recoverable.** Only its SHA-256 is stored,
so a leak of the identity table yields no usable links. If a token is lost,
mint another and let the first expire — there is nothing to look up.

**A link is single-use and scoped to one person.** It authorizes exactly one
passkey enrollment, for exactly one user id. It cannot be used to add a passkey
to somebody else's account, which is why the old global bootstrap token no
longer enrolls anyone.

**Out-of-band delivery is what attests the email.** There is no verification
mail. You type the address when minting, and hand the link to the person you
believe owns it. At connect time (once rosterbot-crq.12 lands) Fantrax's own
`UserInfo.Email` corroborates it.

## Minting an invite

```bash
rosterbot invite --email dave@example.test --name Dave --team team-7
```

The dashboard's admin **Tenants** tab mints the same link (`POST
/v1/tenants/invite`) — the invite form at the top of the tab shows the link
once with a copy button. Either path produces the identical record: member
role, active, `auto_apply` off.

| flag | meaning |
|---|---|
| `--email` | required, unique across users. Cannot be changed later without a migration. |
| `--name` | display name shown in the OS passkey picker. Defaults to the email. |
| `--team` | the Fantrax team this person manages. Still optional to the flag, but a user without one **cannot connect Fantrax** — see below. |
| `--ttl` | how long the link stays valid. Default 72h. |
| `--dry-run` | print what would be created, mint nothing. |

Output:

```
user    fTAmgMmFCgUUTWrSsFRM4dWQvKaEz6lUnEbazvmoHlk3Qay4mkJsGVlz5CCixBmb...
email   dave@example.test
team    team-7 (proven against Fantrax at connect time)
expires 2026-08-17T23:59:17Z

token   G2lfuIS1_AG6Ug1XBnLPbD5c7HkKaTBzHPeHjWoWAyk

Shown once — only its hash is stored. Deliver it out-of-band.
```

The user record is created **now**, not at redemption. That is deliberate: the
email and team uniqueness constraints are enforced while you are still looking
at the terminal, rather than surfacing as a confusing failure when the invitee
clicks their link.

### A user with no team: connect discovers it

`--team` is optional. The connect task proves ownership against Fantrax's own
`MyTeamIDs` either way; what differs is what it compares.

- **A team is named** (an invite with `--team`, `user set-team`, or a choice
  the API accepted): connect **verifies** it. Not among the owned teams →
  `team_not_owned`.
- **No team is named** (an invite without `--team`, or a self-serve signup):
  connect **discovers** it (rosterbot-kr89). Exactly one owned team in this
  deployment's league is adopted and claimed. None → `no_team`. Two or more →
  `ambiguous_team`; nothing is picked.

Discovery reverses rosterbot-crq.18's "an empty team is a failure" on purpose.
What that bead fixed still holds: no path reaches **verified** without
`MyTeamIDs` having named that exact team. Before crq.18 an empty team skipped
the ownership check and the connection was recorded verified having proven
nothing.

`no_team` therefore now means **that Fantrax account controls no team in this
league**, and the remedy is the user's: reconnect with the right Fantrax
account. Records written before this change failed `no_team` for the old
reason (no team assigned) and carry the same string.

These classes speak about the league in `FANTRAX_LEAGUE_ID` only. After that
check passes, connect also records the other baseball leagues of the account.
See "Fantrax leagues of an account" in `docs/tenant-connect.md`.

`ambiguous_team` stores the owned teams (id and name) on the connection
record. `GET /v1/connect` serves them as `owned_teams` for that class only, and
`POST /v1/connect {"team_id":"…"}` answers with a choice. The API accepts a
choice only from that stored set, carries the sealed credentials over, and
starts the connect task again — which then *verifies* the chosen team against
Fantrax. A caller never asserts a team the server has not seen Fantrax report.

## Self-serve signup

`POST /v1/signup` (rosterbot-0kjf) lets a person create their own account with
no invite. It is the **only** tenant-creating route reachable without a caller.

```
POST /v1/signup   {"email":"someone@example.com","display_name":"Someone"}
201  {"user_id":"…","enrollment_token":"…"}
400  malformed body, invalid email, display name over 80 characters
409  the email already has an account (or a signup for it began under 2 minutes ago)
429  too many unproven signup accounts exist (Retry-After: 3600)
501  user or enrollment store not configured
```

The account is an ordinary active member with no team, marked
`origin: "signup"`. The enrollment token is the same primitive an invite uses,
with a 15-minute life, and the client spends it at once on
`/v1/auth/register/*`. The email is **unattested**: nobody vouched for it.

**What the account can do** is bounded where it always was. With no connection
record `AuthorizeRun` denies every job and the dispatch fan-out skips it. It
becomes a usable tenant only by proving, through a live Fantrax login, that it
controls an unclaimed team in this league (`ClaimTeam`).

**How many can exist** is bounded in `internal/lineupapi/signup.go`, by three
rules that share one predicate (created by signup, no proven team) and so never
touch an account an admin made:

| Rule | Effect |
|---|---|
| Cap | At most `Config.SignupMaxUnproven` (default 50) such accounts; then `429`. A soft limit, not a security boundary. |
| Cleanup | Runs inside each signup request. Deletes such an account with no passkey after 1 hour, and any such account — connected or not — 7 days after creation. A failed connection therefore cannot hold a slot for ever. Any read it cannot make keeps the account. |
| Replace | A repeat signup with the same email deletes an attempt that never got a passkey, once that attempt is 2 minutes old. Younger than that it answers `409`, so a person who merely knows the address cannot delete a ceremony in progress. |

**Connect budget.** Signup makes `POST /v1/connect` reachable by anyone, and
each submission is a headless Fantrax login from this deployment whose verdict
`GET /v1/connect` reports. An account with **no proven team** may therefore
start 5 checks per 24 hours (`connectBudget` in `connect.go`); the sixth
answers `429` with `Retry-After`. A team choice spends from the same budget. A
tenant with a proven team is never counted. The count lives on the connection
record, so deleting the account and signing up again starts a new budget.

**Connect ceiling.** All accounts with no proven team together may start 25
checks per 24 hours (`connectLaunchCeiling` in `connectlaunches.go`). Then
`POST /v1/connect` answers `429` with `Retry-After`, and the Lambda logs
`connect refused, … at ceiling 25`. The count is one DynamoDB item for the
deployment (`CONNECTLAUNCHES`), so a new account does not reset it. To open the
window early, delete that item. The window is fixed and opens with the first
check. If the count cannot be read or written, no check starts.

**A check that cannot start.** If ECS refuses the launch, the API answers `502`
and puts the previous connection record back. A pending team choice is then still
there, and the user does not type the Fantrax password again. If there was no
earlier record, the status is `check_failed`. The attempt stays counted in both
limits, because an error does not prove that no check started.

`register/finish` re-reads the user after writing the passkey and takes the
passkey back if the account was deleted during the ceremony.

Accepted risks: `409` reveals that an address has an account (there is no mail
infrastructure to do better), an address can be claimed by someone who does not
own it, and an attacker can hold the cap full for up to 7 days per batch of 50
passkey ceremonies. An attacker who spends the connect ceiling also blocks the
first connect of other new users until the window ends.

The route is reached through an **exact-path** exception to `cfg.authorize` in
`Handler`. Being absent from `adminOnlyRoutes` does not make a route public;
that list only separates members from admins.

On AWS the command needs `STATE_BUCKET` and `IDENTITY_TABLE`; locally it writes
to `.lineup/` and needs neither.

## Enrolling

> **Which hostname?** Enrollment is a WebAuthn ceremony, so it only succeeds on
> an origin listed in `/rosterbot/DASHBOARD_RP_ORIGIN` — since rosterbot-jloe.6
> that is `https://rosterbot.dev` (the apex, and the RP ID) and
> `https://dash.rosterbot.dev`. **Send enrollment links against the apex.**
>
> The `*.cloudfront.net` name is **not** one of them, and this is worth stating
> because it was the correct answer until rosterbot-jloe.4 and reads like a
> working URL: the SPA renders there perfectly and the ceremony is refused for
> RP mismatch at the biometric prompt. It now 301s to the apex, so a stale link
> against it recovers on its own rather than failing at the last step — but
> mint new links against the apex, not against it.

The invitee opens the dashboard with the token and enrolls a passkey. Their
device prompts for Touch ID / Windows Hello / a security key, and on success
they are logged in immediately.

Under the hood, `register/begin` reads the link to learn who the ceremony is
for, and `register/finish` **redeems** it. The ordering matters: if the user
abandons the ceremony — closes the tab at the biometric prompt — the link is
still unspent and they can retry. Burning it at `begin` would destroy a
single-use link on a ceremony that never happened.

## Logging in

Login is *discoverable* (usernameless). The user clicks "Sign in with passkey",
their authenticator offers whichever resident credential matches the site, and
the server learns who they are from the credential itself.

There is nothing to type, and `login/begin` deliberately returns a challenge
whether or not anyone is registered — so it cannot be used to probe which
accounts exist.

## Adding a second device

A logged-in user can enroll another passkey from the **Passkeys** section of
the Settings page — where each passkey can also be named ("Jon's phone") and
shows its registration date. No invite link is needed; the existing session
authorizes it.

This is worth encouraging at onboarding. A user with two devices has a recovery
path that does not involve you.

## Recovery: a lost device

An invite and a recovery are the same primitive — an enrollment link scoped to
an existing account. Mint one from the admin **Tenants** tab ("Recovery link"
on the user's row, `POST /v1/tenants/{id}/recovery`). Do **not** re-run
`rosterbot invite` with the same email: invite *creates* a user, so it refuses
with `email already claimed` rather than minting a recovery link.

They enroll a new passkey with it. Then revoke the lost credential from the
Passkeys section of the Settings page — revocation removes both the credential and its lookup index, so a
revoked passkey stops working immediately rather than merely being hidden.

The last passkey of an account cannot be revoked: `DELETE /v1/auth/passkeys/{id}`
answers `409`. The account has no password, so nobody could sign in to it again.
Add another passkey first. To remove the account, use `DELETE /v1/me`.

If **everyone** is locked out (for the CloudFront caveat below, or any other
reason), the operator's bearer token still reaches the API and can be used to
mint links. It is deliberately independent of the user store: it keeps working
when DynamoDB is unreachable, when a migration has not run, and when
authorization itself is broken.

```bash
ROSTERBOT_API_TOKEN=$(aws ssm get-parameter --region us-west-1 \
  --name /rosterbot/ROSTERBOT_API_TOKEN --with-decryption \
  --query Parameter.Value --output text)
curl -H "Authorization: Bearer $ROSTERBOT_API_TOKEN" https://<DashboardUrl>/v1/runs
```

## What each account can do

| | member | admin |
|---|---|---|
| Own lineup, runs, trades, reports | ✅ | ✅ |
| `GET /v1/infra` (deployment health) | ❌ 403 | ✅ |
| Launch own-team jobs (`optimize`) | ✅ | ✅ |
| Launch league-wide jobs (`archive`, `recap-site`, …) | ❌ 403 | ✅ |
| Mint invites | ❌ | ✅ (CLI or Tenants tab) |

New users are created as **members** with `auto_apply` **off**. Auto-apply is
the setting that lets the bot write to a roster, and it is turned on
deliberately by a person — never inherited from onboarding.

Sessions last 30 days. Incrementing a user's `token_version` invalidates every
session they hold, for that user alone.

## Troubleshooting

| symptom | cause |
|---|---|
| `403 not authorized to register a passkey` | Link expired, already redeemed, or wrong token. Mint a new one. |
| `403` when using the **bearer token** to register | Expected. The bootstrap token no longer enrolls passkeys — use an invite link. |
| `400 passkey registration failed` | Origin mismatch. The RP origin is fixed; locally `serve` only works on `http://localhost:8080`. |
| `401` on every route right after a successful login | The session's user record is missing. On a fresh deployment run `rosterbot migrate-identity --apply`. |
| `login failed` on a credential that used to work | The credential is not in the identity table. Login reads DynamoDB only; the legacy `webauthn/identity.json` is no longer consulted. |
| Everyone logged out at once | Expected after a `SessionSecret` rotation, or after the deploy that added a subject to session cookies. Log in again. |

## Known risk: passkeys are bound to the domain

Passkeys are cryptographically bound to their **RP ID**, which is currently the
CloudFront distribution's hostname. There is no migration path for that binding.

If the distribution is ever *replaced* rather than updated, its hostname changes
and **every enrolled passkey stops working at once**. Recovery is an invite link
per person, which is why the bearer token matters.

Two mitigations: treat the `DashboardCdn` logical id as load-bearing
infrastructure, and alarm on any change to the SSM parameter
`/rosterbot/DASHBOARD_RP_ID` — that change *is* the mass-invalidation event.

Moving to a custom domain would remove the risk permanently, and would have to
happen **before** onboarding people, since it invalidates existing passkeys too.

## What users should be told

Two things were decided deliberately and should be stated plainly to anyone
being onboarded, rather than discovered later:

- **The admin can read any user's data**, including their trade valuations and
  lineup decisions. The admin is also a competitor in the league.
- **Once Fantrax connect ships, the bot stores the user's Fantrax password**
  (encrypted; only the job runner can decrypt it, never the public API) so it
  can re-authenticate unattended.

Someone who would decline either deserves to decline before handing anything
over.
