# Change a service

Open a service from **Services** to see its page. Owners and Admins can
change it.

## Its address and details

The top of the page shows the service's **address**, where it's reachable
from, and which server it **runs on**. **Technical details** shows its
version and the folders its data is in.

## Settings

Most of a service's settings are in the service itself, and its page links
straight to them (for example, Vaultwarden's admin panel).

Some settings belong to Roostack. The service's page sums them up under
**Settings**; choose **Edit settings** to change them:

Web address
:   Changing it will move the service to the new address, and links to the
    old one will stop working.

The service's own options
:   Whatever the service lets Roostack set, such as whether anyone can sign
    up.

The media libraries it reads
:   For a service that plays media (see [Media libraries](../servers/media-libraries.md)).

How it updates
:   See [Updating by itself](#updating-by-itself) below.

One **Save** will keep all of it. It will restart the service, making it
unavailable for a moment, only when its address, options, or libraries
changed.

Below is its **Name**: what it's called
on your pages. Renaming it won't change its name in folders, containers,
and backups.

## Memory

The **Memory** card says how much memory the service is using, what its
package expects, and how much it may use before its server slows it
down. Roostack keeps 400 MB of each server's memory for itself and the
system, and the services share the rest. When they would together need
more than that, Roostack holds each one to about twice what its package
expects, so that one busy service doesn't slow the others down. On a
server with room to spare, it doesn't hold a service to its figure, so
one that sometimes needs a lot (Immich learning about your photos,
Jellyfin converting a film) can use what it needs.

If a service is slow and its page says its server is slowing it down,
choose **A limit** and give it more, or **No limit**. **Automatic** goes
back to Roostack's choice. Saving won't restart it, and a service is
never stopped for using too much: it's slowed down while its memory is
moved to swap on the disk.

??? note "For technical users"
    A service's limit is `MemoryHigh` on its slice,
    `roostack-services-<name>.slice` in
    `/var/lib/roostack/home/.config/systemd/user/` (a hyphen in its name
    is written `_`), under `roostack-services.slice`, whose `MemoryHigh`
    is the server's memory less 400 MB. The choice is `memory_limit:` in
    `/var/lib/roostack/services/<name>.yaml`: a size, `none`, or nothing
    for Roostack's choice. `systemctl --user status
    roostack-services.slice` (as the roostack user) shows the tree.

## Environment variables

Many apps read options from environment variables, far more than a package
makes settings (Forgejo's email, HedgeDoc's hundred or so options). The
Owner can give a service more of them under **Environment variables**, at
the bottom of its settings. Each one goes to the service just as you type
it, and Roostack will keep it through updates, backups, and moving the
service to another server. Where the package says where the app lists its
options, the card links there.

- **Add one** in the row at the end: its name, its value, and **Secret**
  for a password or a token. With more than one container, choose which
  will read it.
- **Change or remove one** in its row. A secret shows as **Hidden**:
  **Show** will show its value to you (and record that in the audit log),
  and **Replace** gives it a new one.
- **As text**, the same variables are one `NAME=value` a line, as in a
  `.env` file, so you can paste one as it is: quotes around a value and
  `export` in front are fine, and blank lines and `#` comments are left
  out. A secret shows as `‹hidden›`: leave it to keep its value, type over
  it to replace it, or delete the line to remove it. **Continue** will show
  what's going to change before anything is saved, with **Secret** ticked
  for names that look like passwords or tokens: change any it got wrong.

The variables the package sets itself, such as its database's password or
its own address, can't be given here, as changing them would break the
service: the card lists them. Saving a change will restart the service.
Roostack can't check what a value means, so a wrong one can stop the
service starting; removing the variable will start it as it was.

??? note "For technical users"

    The variables are kept in the service's instance file
    (`/var/lib/roostack/services/<service>.yaml`, under `env:`), which is
    backed up and moves with it. A secret's value isn't there: it's a
    Podman secret on the server running the service,
    `roostack-<service>-env-<container>-<name>-<n>`, given to the container
    as that variable (`Secret=…,type=env`), with a new one for each new
    value so that the container restarts with it, and the old one deleted
    once nothing uses it. The container's file on the service's technical
    side shows them after the package's own (`Environment=`). Up to 100 a
    service, each value up to 4 KB, and no line breaks.

## Tokens and passwords Roostack made

Some services need a password or token that Roostack creates for you, such
as Vaultwarden's admin token. Choose **Show** to see it. Showing it is
recorded in the audit log.

## Actions

Some services offer **actions**: things you'd otherwise need a command line
for, such as resetting someone's password in Forgejo. Open the action, fill
in what it asks, and choose its button. Its result will show underneath.

## Scheduled tasks

Some services need upkeep that their app doesn't do by itself, such as
Seafile freeing the space that deleted files leave behind. Their page has
**Scheduled tasks**, each with how often it runs, when it last ran, and how
long it took. Roostack runs them at night, after the backup, one at a time
and only while the service is running; a task that couldn't run (the
server was off, or the service stopped) will run the next night instead.
**Run now** runs one as soon as nothing else is happening on the server,
such as a backup or an update.

A task that runs for longer than its package allows will be stopped by
restarting the container it runs in, which stops the service for a
moment, and it counts as not working.

If a task doesn't work twice in a row, it will show under **Needs
attention** and be emailed like other problems. Its page says what went
wrong; **Try again** runs it again, and otherwise Roostack will try again
the next time it's due.

## Extra connections

A few services use connections other than the web, such as git over SSH in
Forgejo. These are off until you turn them on under **Extra connections**:
tick it, choose the port on the server, and **Save**. The page will then
show the address to connect to. Extra connections are open to your home
network, and to the [lab's VPN](../settings/vpn.md) devices you let
reach the service.

The Owner can let one in from anywhere instead, under **Who can connect**:
for an app with its own key or sign-in, such as RustDesk's server, which
refuses clients without its key. The page will then say the address to
connect to from outside, and what that needs:

- **Port forwarding at home:** forward that port on your router to the
  server (TCP or UDP, as the page says).
- **Through a cloud server in the lab:** nothing to change on your router.
  The cloud server will pass the connections on, though the service will
  see the cloud server's address rather than each client's (RustDesk then
  relays every session through its own relay).
- **Through Roostack Cloud's relay:** the relay carries only web addresses
  and the lab's VPN, so nobody outside your home can reach the connection.
  For that, choose port forwarding at home or a cloud server in the lab
  under **Settings → Public access**.
- **A server on the internet:** its provider's firewall, if it has one,
  has to allow the port.

A service with no web address, such as RustDesk's server, gets a name of
its own for its connections, `rustdesk.<your address>` unless you choose
another when installing it or under **Edit settings** (**Address**), and
once a
connection is open to anyone, Roostack will point that name at the way in
in public DNS, as it does for a public web address.

A few use a well-known port that a service can't listen on by itself, such
as port 53 for DNS in Pi-hole. The service listens on another port (5053),
and this server's firewall will send connections to port 53 there, so
devices can use the usual port. Such a port can't be opened to the
internet: a DNS server anyone can ask gets used in attacks on others.

## Turning it off for a while

**Turn it off for a while**, near the bottom of its page (Owners and
Admins), will stop the service and keep it stopped, after restarts too,
until someone turns it on again: for a service you don't need for now, or
one you'd rather nobody used until you've looked at something. Nothing is
deleted:

- its data and settings will stay as they are, and so will its last
  backup; backups won't take a new copy of its database while it's off;
- its address and ports stay reserved for it, and anyone who opens its
  address will get a page saying it's turned off;
- updates will wait until it's on again.

Its page will say who turned it off and when, with **Turn it on**. It
shows as **Off** on Home and Services, which isn't counted as a problem,
and monitoring won't check it meanwhile.

??? note "For technical users"

    It's `off:` in the service's file (`/var/lib/roostack/services/<name>.yaml`),
    with who and when. The apply then removes its Quadlet files except its
    network's, which stops its containers, and its Caddy site answers
    with a 503 and the "turned off" page. From the server:
    `sudo roostack service off <name>` and `sudo roostack service on <name>`.

## Updates

When the service registry has a newer version of a service, its page will
say so, with what kind of update it is (a fix release, a feature release, a
new major version, or an improved Roostack package for the same version).
Some updates come with **notes**: things to know before updating, such as a
step the app takes afterwards. Read them first. Services with an update are
also listed under **Needs attention** and marked **Update** on **Services**,
which will link to the **Updates** page while there are any.

Choose **Update now** to update it. Roostack will:

1. download the new version while the old one keeps running;
2. back up the service's server (only what's changed since the last backup
   will be uploaded);
3. switch the service to the new version, which will make it unavailable
   for a minute or so;
4. check it works: it must run for a minute without stopping and answer its
   own health checks.

If the new version doesn't work, Roostack will go back to the version you
had and say so on the page and under **Needs attention**. It won't try that
version again by itself; **Try again** will. The app may already have
changed its data for the new version: if the service isn't working as it
did, the Owner can put back the backup taken just before the update.
Settings you change while an update is running will be kept either way.

If the service's own backup doesn't work, Roostack won't update it, and the
page will say why. Once you've put that right, choose **Try again**.
**Update anyway…** is there too, for when you'd rather not wait: it will ask
first, saying when the last good backup was, because there may be no way back
if the new version changes the service's data. It's for that one update, and
automatic updates never do it.

Without backups set up, you can still update, but there's no copy of the
service's data to go back to.

If your servers have different kinds of processor, the newest version may
have no build for the one this service's server has. The page will then say
so instead of offering it; it will be offered once the service registry has
a build for that processor.

A service installed from **your own** package updates when the Owner adds a
newer version of that package under **Add a service → Add your own**; it
never takes a version from the service registry. If the newer version asks
for things the one it runs didn't (such as an image that isn't pinned), the
page will list them, and only the Owner can update it, after ticking that
they've read them. Such an update never happens by itself.

### Several at once

**Services → Updates** lists every service with an update: the version it
runs and the new one, what kind of update it is, what to read first, and
whether Roostack would apply it tonight anyway. Fix releases and improved
packages are ticked when the page opens; tick or untick the others, or use
**Choose: fix releases · all · none**. On a phone, the table scrolls
sideways.

- An update with **notes** will open them when you tick it, and it's
  chosen once you've said you've read them.
- An update that can't be chosen says why in the same row: the service is
  turned off, the new version needs something Roostack can't ask for yet,
  or it asks for more than the version it runs, so only the Owner can
  update it, from its own page.

**Update now** will ask first, listing what will update on each server.
Roostack will back up each server once, then update its services one at a
time and check each one, as above. If one doesn't start, Roostack will put
its previous version back and continue with the others. The page will show
how they're going, and you can leave it meanwhile.

**Update tonight** will leave them for the night: after each server's
nightly backup, Roostack will update them as it does automatic updates,
whatever each service's own choice below says. Until then, the page and
each service's page will say so, with **Cancel**. If a server's nightly
backup doesn't finish, Roostack will try its updates again the next night,
and if a newer version comes meanwhile, Roostack will cancel the choice:
have a look at the new one first. A server without backups set up has no nightly backup to
wait for, so its services can only update now.

### Updating by itself

On the service's page, choose **Edit settings**, then under **Updates**
choose how it updates, and **Save**:

Tell me
:   The default. Updates will be shown here and under **Needs attention**,
    and you'll apply them.

Fixes
:   Roostack will install fix releases and improved Roostack packages for
    the same version by itself.

Fixes and features
:   Not new major versions, which can change how the app works.

Everything
:   Including new major versions.

Automatic updates happen at night, after the server's backup. They wait for
you when backups aren't set up, when an update has notes to read, or when
that version didn't work before. If Roostack stopped a service because the
registry says its version is dangerous (below), and a fix is out that the
service's choice would take, it will update straight away instead of waiting
for the night.

??? note "For technical users"

    The update is to the version the registry offers, the same one **Add a
    service** would install. The kind comes from the app's version (the part
    before `-roostack.`), read as major.minor.patch; a version that doesn't
    look like that only updates automatically on **Every update**. While it
    switches, the update holds the server's maintenance queue, so no backup,
    OS update, or restart starts in the middle. The check is every unit
    active, `health.cmd` passing inside its container, and `health.http`
    answering below 500 through the route's port, with no restarts, for a
    minute within five. Going back uses the lab's copy of the previous
    package and the image Podman still has; data isn't rolled back. The
    service's instance file (`/var/lib/roostack/services/<name>.yaml`) holds
    the version and the choice (`updates: notify`, `patch`, `minor`, or
    `all`), and the full log is in **Settings → History**.

## When the registry withdraws a version

The service registry can withdraw a version of a service that turns out to
be broken or unsafe, saying why, often with a link to read more. Roostack
will then say so on the service's page and under **Needs attention**. There
are three kinds:

Notice
:   Something to know, such as a step to take after updating. The service
    will continue as before.

Warning
:   The version shouldn't be used. The service will keep running, but that
    version can't be installed any more. Update it when a fixed version is
    out (the notice will then have **Update now**), or remove it.

Stop
:   The version is dangerous: malicious, or being attacked with no fix yet.
    Roostack will stop the service, turn its addresses off, and say so on
    its page, under **Needs attention**, and by email. Everything it stores
    will be kept, and so will its backups. Wait for a fixed version and
    update it (the notice will then have **Update now**, and it may update
    by itself: see [Updating by itself](#updating-by-itself)), or remove
    it.

If you understand the risk and need the service now, the Owner can open
**Start it anyway…** on its page. **Make it private first** is ticked when
the service is public: it will keep out whoever is attacking that version,
since only devices at home (or on a VPN) can reach it. Roostack won't stop
that version again, but will keep showing it under **Needs attention** until
you update or remove it.

The Owner can turn stops off in [Settings → Updates](../settings/updates.md#services-you-can-install):
a stop will then be shown as a warning.

Roostack never removes a service or deletes its data because of the
registry.

??? note "For technical users"

    Whether a service is stopped isn't saved: on every change, the
    controller checks each service's version, and the SHA-256 of the lab's
    copy of its package, against the newest index it has. So a stop the
    registry lifts lets the service start again by itself. **Start it
    anyway** saves `started_anyway: <version>` in the service's instance
    file, and updating to another version ends it. When it's stopped, its
    containers' unit files and its Caddy site are removed. Its folders,
    secrets, and Podman network stay. A database on Roostack's own image
    (Postgres, MySQL, MariaDB, or Redis, when the package names no image)
    keeps running, so backups continue as before. A database on an image the
    package sets runs until one more backup of the server has finished
    (Roostack starts one straight away), then stops too. Later backups keep
    that last dump.

## Moving it to another server

If you have more than one server, the Owner can move a service to another
one: see [Move a service](../servers/move.md).

??? note "For technical users"

    Settings and the web address live in the service's instance file,
    `/var/lib/roostack/services/<name>.yaml`; saving rewrites it and applies
    the change, which restarts the containers whose unit files changed.

    **Extra connections** are the package's `ports:`. Turning one on
    publishes the container's port on the server's port (1024 or above) and
    opens it in the firewall for your home network (LAN ranges), or for
    anyone once the Owner chooses (`ports.<name>.exposure: public` in the
    service's file). The port is published on the service's own Podman
    network, whose port forwarding (`rootlessport`) gives every connection
    Podman's address on the server (in `10.89.0.0/16`) rather than the
    visitor's, unless the container has `client_addresses: true` and keeps
    each client's own. Then an app that trusts nearby or private addresses
    more, such as letting them in without signing in, will trust everyone on
    the internet, and one that blocks an address after wrong passwords will
    block every visitor at once. So a package says whether its app trusts
    nearby addresses on each port (`trusts_local`), and a port whose app
    does, on a container that doesn't keep clients' addresses, stays on
    your home network and the lab's VPN: its card says so instead of
    offering "Anyone on the internet".

    Through a cloud server in the lab, its firewall sends the port on over
    WireGuard to the controller, which sends it on to the server that runs
    the service (nftables DNAT), or straight to that server over a link of
    their own. For a container that keeps clients' addresses, each hop
    sends it through an IP-in-IP tunnel inside WireGuard (`roostack-t<n>`
    interfaces) without changing the visitor's address, so the app sees
    the visitor's own: connections that came through a tunnel are marked
    with its number, and a routing table of the same number sends their
    answers back through it (`ip rule show pref 5200`). Other ports leave
    each hop with that server's address (masquerade), since Podman would
    hide the visitor's anyway. CrowdSec and Roostack's rate limits only see
    web addresses, not extra connections.

    **Actions** are package `action` hooks, run with `podman exec` in the
    service's container. Their inputs reach the command only as
    environment variables on standard input and aren't written to the audit
    log (only the action's name and whether it worked).

    **Scheduled tasks** are package `schedule` hooks, run the same way. Each
    server queues the ones due on its maintenance coordinator right after
    the nightly backup and OS updates, so they never overlap a backup, a
    restore, or an update, and a pending restart waits for a task to
    finish. A weekly task's weekday and a monthly task's day (1 to 28) come
    from its service's and task's names, so a server's tasks are spread out.
    Each run is in **Settings → History** under Scheduled tasks, with its
    log; what each task last did is kept in the server's database, under
    `hooks.<service>.scheduled.<task>` in its settings.
