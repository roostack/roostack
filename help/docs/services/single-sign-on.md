# Single sign-on

**Single sign-on** gives everyone one account for the lab's services: the
one they have for Roostack. They sign in once, on your lab's own sign-in
page, and each service knows who they are. You choose who can use each
service, and the sign-in page wears your lab's name, logo, and colours.

It's for services whose package says how to take it (the service's page
says so). Your lab needs its address first: the sign-in page is at
`my.` and your lab's address.

## Turning it on

When you install an app that can use it, the install form has **Sign in
with your lab's account**, ticked: leave it ticked and the app will start
with single sign-on on. It's offered once your lab has an address, on any
of your lab's servers.

Later, on the service's page, under **Single sign-on**, choose who can sign in,
then **Turn on single sign-on**. Owners and Admins can turn it on; only an
Owner chooses who can sign in. Roostack will then:

- for an app that signs people in itself (such as Mealie), register it with
  the sign-in page, give it its settings and a secret, and restart it,
  which will take a few seconds. The app will make each person an account
  the first time they sign in. What it will do with an account someone
  already has in it depends on the app, and the card will say: some will
  find it by the person's **email address** or **username**, so check
  them on **Settings → People** first, and some will keep it separate;
- for an app with no accounts of its own (such as Stirling-PDF), put it
  **behind the sign-in page**: everyone will sign in before they reach it.

Some apps keep their sign-in settings in their own database (Forgejo,
Wiki.js): once the app has restarted, Roostack will run its
**single sign-on step** inside it, which will set them. The card will say
while it runs, and if it fails, why, with **Try again**; the app will keep
working with its own passwords meanwhile. Roostack will run the step again
by itself when your lab's address or name changes.

While single sign-on is being turned on or off, the card will say what's
happening (Roostack applying the change, the app restarting, the single
sign-on step running) and then that it's done. If the app keeps stopping
as it starts afterwards, the card will say so, with the command that shows
its log: often it's that the app can't reach the sign-in page. Turning
single sign-on off again will put the app back as it was.

The card says what still uses the app's own sign-in, such as its phone
apps or API tokens, and anything else to know: Paperless-ngx, for one,
doesn't find an account it already has by its email, so its administrator
signs in with their password once and connects single sign-on on their
profile page. Wiki.js 2 gives everyone who signs in an account of their own
that can read and edit pages (its administration stays with the account
made at install), Wiki.js puts them in a group that can read and edit pages
(and the lab's Owners and Admins in its Administrators), and Papra, while
single sign-on is on, is reached only through the lab's sign-in page.
Outline has no sign-in of its own, so single sign-on stays on for as long
as it's installed, and the first person to sign in becomes its administrator. Where the app had an administrator before
(made when you installed it), some apps find it by your username or email
and some can't: the card's note says which, and what to do.

Some apps have a sign-in of their own that can't use the lab's, such as
Docmost. They can still go behind your lab's sign-in page, and the install
page and the service's page will call it that rather than single sign-on.
It protects the way in, so only the people you choose can even reach the
app, but it doesn't sign them in: they'll sign in on your lab's page, then
again with the app's own account.

Some apps can't take single sign-on: Jellyfin, Plex, ntfy, and Radicale,
whose phone, TV, and desktop apps sign in by themselves, and, for now,
Uptime Kuma, PhotoPrism, Lychee, and Ghost.

### Apps set through their own settings pages

Audiobookshelf and Wiki.js take their sign-in settings only from their
administrator, so Roostack keeps a **key** to each one, which the app
makes when it's installed. Neither app can make a key with less power:
Audiobookshelf's has its administrator's, and Wiki.js's has full access.
Roostack never shows it, and it's in the app's backup like its other
secrets.

An app installed before Roostack kept its key will ask you to **connect
Roostack** to it first: the card's link will open the action, which will
ask for the app's administrator username or email and password once.
Roostack will use them to make the key and keep only the key. Use it again
if the key is lost, for example after the app's administrator account was
deleted.

## Turning it off

**Turn off single sign-on…** on the card. People will then sign in with the
app's own passwords again. Accounts the app made when someone first
signed in with single sign-on have no password of their own: give each
one a password in the app (Forgejo's **Reset a password** action, say).

For an app set by its single sign-on step, Roostack will run the step once
more to undo it, then delete the app's client secret. Forgejo will keep its
"Sign in with …" button if accounts were made through it (it won't delete
a sign-in method that's in use); the button will then lead to a page saying
single sign-on is off.

## The whole picture

**Settings → Single sign-on** shows it all in one place: which services
use it and who can use each, which ones keep their own accounts, who can't
sign in yet because they have no email address, and whether the sign-in
page is working. **Settings → People** has a card of it too.

## Who can sign in

**Everyone in the lab**, or the **groups and people** you choose. Make
groups, such as Family or Friends, on **Settings → People**; a group's
**Change…** also lists the services it can use. Someone without access who
tries will be told who to ask.

Members see only the services they can use on Roostack's home page.

The lab's **Owners and Admins** are admins in apps that can make someone
an admin from single sign-on (Mealie, for one), and the card's **Admins in**
line will say so. In other apps, admins are chosen in the app itself.

## Signing in

The sign-in page asks for a username (or email address) and the person's
Roostack password, then their two-factor code if they use one. **Keep me
signed in** will keep them signed in on that device for 30 days; otherwise
until the browser closes, and at most 12 hours. Under **Settings → Single
sign-on → Signing in** you can untick it by default, or ask everyone for
two-factor (Owners always need it, and Admins whenever Roostack's pages
can be reached from the internet).

When a server other than the one that runs the lab serves services behind
the lab's sign-in itself (such as a server at home, with the lab run by a
cloud server), it asks the sign-in page about every visit, so while your
home's internet is down they won't open. **Keep people signed in at home
while the internet is down**, under the same heading, is on unless you turn
it off: that server will then let in the people the sign-in page let in
during the last 24 hours, only while it can't reach the sign-in page, and
its log will say so. It will check for the sign-in page every 5 seconds
and ask it again as soon as it answers. Someone signed out or removed from the lab in
that time could still get in until the server reaches the sign-in page
again, so turn it off if that matters more to you. Apps that sign in with
the lab keep their own sessions anyway: people already signed in will
continue, and only new sign-ins will wait for the internet.

Someone with a temporary password will choose their own on Roostack's pages
first.

### Passkeys

Anyone can add a **passkey** on Your account → **Security**: their
fingerprint, their face, or their device's PIN will then sign them in
without a password or code. **Sign in with a passkey** is above the
username box, and the browser offers it in the username box too. A
passkey only works on the lab's own pages, so a fake sign-in page can't
steal it, and it counts as two-factor on its own, since the device checks
it's them each time. Roostack will also accept it instead of a code
wherever it asks someone to confirm it's them, such as before showing the
recovery key.

Adding one asks for the person's password and code first (or a passkey
they already have), and Roostack will email them that one was added. The
password and code keep working too, and they're needed where passkeys
can't work: through the SSH tunnel, and before the lab has an address.

??? note "For technical users"
    Roostack keeps only each passkey's public key, in its database
    (`/var/lib/roostack/roostack.db`, table `passkeys`), with the domain
    it was made for. Passkeys are made for the lab's domain (the relying
    party ID), so one works at `my.` and `roost.`, and Roostack accepts
    them at those two addresses only, never at an app's. It asks the
    device to verify the person every time and doesn't ask which make of
    device made one (no attestation). If the lab's domain changes, passkeys
    made for the old one stop working: people sign in with their password
    and code, and add new ones. Roostack uses
    [go-webauthn](https://github.com/go-webauthn/webauthn).

**Signing out** of the sign-in page will end access to services behind it
at once, and to Roostack's own pages. Apps that keep their own sign-in
(Mealie, say) will stay signed in until you sign out there too.

## Roostack's own pages

Once a service uses single sign-on, Roostack's own pages will sign in
through the same page: open them at their address (`roost.` and your lab's
address) and you'll be sent to the sign-in page, then straight back to the
page you asked for. Someone already signed in there for a service won't
have to sign in again. The sign-in page lists Roostack's pages with the
services.

- **Members** stay signed in to Roostack's pages for as long as their
  sign-in lasts.
- **Owners and Admins** will still be signed out of Roostack's pages after
  the time chosen under **Settings → People → Signing in to Roostack** without using
  them (30 minutes unless you change it), since those pages can change the
  whole lab. They'll then enter their **two-factor code** on the sign-in
  page (an Admin without two-factor, their password) and continue; their
  services will stay signed in meanwhile.
- **Signing out** of Roostack's pages will sign you out of the sign-in page
  too, and the other way round.

Through the SSH tunnel, at a local address, or before any service uses
single sign-on, Roostack's own login page is the way in, as before. It's
also the way in while the sign-in page can't be reached yet, such as while
the first service to use it is still downloading, and Roostack will check
for the sign-in page every few seconds. It's also at `/login?here` on
Roostack's address, should the sign-in page ever be out of reach.

## Who can reach the sign-in page

The same people who can reach the services using it: home and VPN only
while they're all private, and anyone once one of them is
[public](public.md), or once Roostack's own pages are (a lab on the
internet), with the same protection as a public service (CrowdSec, known
exploits blocked, a strict limit on password tries).

## Its look

The sign-in page has the lab's name, logo, and colours, chosen on
**Settings → [Name and look](../settings/index.md#name-and-look)**.

??? note "For technical users"

    - The sign-in page is Roostack itself, on its own listener
      (`127.0.0.1:8482`), separate from Roostack's own pages. It's an
      **OpenID Connect provider**: discovery at
      `/.well-known/openid-configuration`, the authorisation-code flow
      (with PKCE when the app sends it), refresh tokens (each swapped once,
      then working again for a minute for an app retrying after a lost
      answer), and ID tokens
      signed RS256 with the key in `/var/lib/roostack/sso/signing-key.pem`.
    - Apps are told `sub` (a fixed random ID per person), and what their
      scopes ask for: `name` and `preferred_username` (`profile`), `email`
      and `email_verified` (`email`), and `groups` (`groups`): `users`,
      plus `admins` for the lab's Owners and Admins. ID tokens also carry
      `auth_time`; `prompt=login` and `max_age` ask for the password
      again.
    - Checked with the OpenID Foundation's conformance suite (Basic OP and
      Config OP plans).
    - An app's client ID is the service's name; its secret is the Podman
      secret `roostack-<service>-sso-client-secret`, deleted once single
      sign-on is off. For an app on another server, the server that runs the
      lab makes the secret, keeps its own copy for the sign-in page, and
      hands it over with that server's assignment. The app's container
      finds `my.` your address through an `AddHost` line pointing at the
      Caddy of the server that runs the lab: the server itself, or that
      server's address on the lab's network (`100.96.0.1`) from another
      one, where its firewall lets the lab's servers reach port 443 for it.
    - An app set by its single sign-on step (an `on: sso` hook) gets
      `ROOSTACK_SSO=on` or `off`; Roostack keeps a fingerprint of what it
      was last given (on or off, its command and settings, its secrets'
      names but not their values) and runs it whenever that changes. Its
      output is on the card's **Details**, with any secret replaced by
      `[secret]`.
    - Audiobookshelf's and Wiki.js's keys are the Podman secrets
      `roostack-<service>-settings_key`.
    - Paperless-ngx's provider list, which holds its client secret, is a
      Podman secret made from a template
      (`roostack-<service>-sso-env-…`), passed as an environment variable:
      never in a file Roostack writes.
    - Walled services use Caddy's `forward_auth`. Each service's address
      gets its own cookie, which Caddy removes before the request reaches
      the service; `Remote-*` headers from visitors are removed on every
      address.
    - Groups, who can use each service, and sign-ins are in Roostack's
      database, backed up with the server.
    - Roostack's own pages sign in through `/login/sign-in`, which sets a
      short-lived cookie and goes to `my.…/roostack`; the sign-in page
      sends the browser back to `/login/sign-in/callback` with a code that
      works once, within a minute, and only in the browser holding that
      cookie. The session it makes there is linked to the sign-in in the
      `sessions` table (`sign_in`) and is deleted with it.
