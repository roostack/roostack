# Monitoring

Every minute, Roostack checks that each of your services answers at its
address and how each of your servers is doing, and tells you when
something needs you. **Monitoring** in the sidebar shows every check:
whether it's up now, its uptime over the last 30 days, and a bar for each
day.

## How each server is doing

**Servers**, at the top of Monitoring, shows each server's processors,
memory, swap, and temperature now. **Details** opens the server's own
page:

- its figures now: how busy its processors are and its load, memory and
  what's free, swap, network in and out, and the temperature where the
  server reports one;
- **Over time**, for a day, a week, or a month, with each chart's busiest
  moment;
- **What's using it**: each service's memory and processor time over the
  last hour. A full bar is all of the server's memory, or all its
  processors busy. What's left over is the system itself and its caches.

Roostack will tell you, on Monitoring, under **Needs attention**, and by
email (**Problems**), when a server:

- has had less than 10% of its memory free for 15 minutes;
- has been swapping heavily (reading memory back from its disk) for 15
  minutes, which slows its services down;
- has a temperature at its sensor's high mark (or 90 °C where it gives
  none) for 3 minutes.

A server's settings page links to its page here (**How it's doing**).

### A live view with Glances

For everything on a server as it happens (each process, the disks,
sensors, and more), Owners and Admins can turn on
[Glances](https://github.com/nicolargo/glances) under **Live view** on the
server's page. Roostack will download Glances' official image (about
125 MB) and run it on that server, and it will open at an address of its
own, `glances-<server>.<your domain>`, so your lab needs an address first.
Until Glances is ready, the card will say it's starting, and its address
will show there by itself once it answers.
You sign in there as you do for services, and only Owners and Admins are
let in. Roostack keeps the history; Glances is for looking at the server
now.

??? note "For technical users"
    Roostack pins Glances' image by its digest and updates it with
    Roostack's own releases. It runs as the container `roostack-glances`
    under the `roostack` user, seeing the host's processes (`--pid=host`)
    and network and reading `/sys`, with a read-only filesystem, no
    capabilities, and no Podman socket. On the server running Roostack it
    listens on `127.0.0.1:61208`; on another server, on its address on
    Roostack's network, where its firewall lets only the controller in.
    Caddy serves it behind single sign-on, at an address of its own so
    that its scripts never run on Roostack's address. Because of the
    container's user namespace, other users' processes show as `nobody`
    and Roostack's own as `root`. Turning it off stops and removes the
    container, and Roostack deletes the image a week later, as it does
    others no longer used.

## What's checked

Nothing to set up: Roostack checks by itself

- **each service's address**, as a browser would ask it. It's up if it
  answers within 10 seconds, with a valid certificate and without an error.
  A sign-in page counts as up.
- **each of the lab's other servers**, over the lab's own network.
- **the lab's address**: that devices at home find your server at it.

A service you stopped, or one that's being installed, updated, or restored,
is **paused**: it isn't counted as down.

Roostack checks from inside your lab. So it can't tell whether your router
lets the internet in, and if the server running Roostack is off, nothing is
checked.

## When something stops answering

After three failed checks in a row (so one slow answer doesn't count), the
service will show as **Down**, under "needs attention" on Home, and on
Monitoring with what went wrong. If it lasts a few minutes, Owners and
Admins will be emailed, as for other problems (the
**Notifications** tab of Your account says which emails you get). When it answers again, the
email will say so.

Roostack also warns when a service's certificate is close to expiring:
Caddy renews certificates well before then, so it means renewing is
failing.

## A check's details

**Details** beside a check shows its last 90 days, its uptime over a day, a
week, a month, and three months, how long its answers take, the times it
was down and what came back, and exactly what's asked.

Each service's page also has an **Uptime** card.

## Your own checks

To know about something else on your network, such as your router, a NAS,
or a printer, choose **Add a check…** under **Your own checks** and give

- a **name**, and
- an **address**:
    - a web address (`https://nas.local:5001`): up if it answers without an
      error. Many routers and NASes have their own self-signed certificate:
      tick **Don't check its certificate** for those;
    - a name or IP address (`192.168.1.1`): up if it answers a ping;
    - one with a port (`printer.local:631`): up if something listens there.

Untick **Tell me when it stops answering** for one you only want to see.
To remove a check, open its **Details**.

## The public status page

An Owner can turn on a public status page at `status.` and your lab's
address, for the people who use your services to see whether they're
working. It shows only what you tick: each one's name, whether it's up,
and a bar of its last 90 days. Never an address or what went wrong.

Services open to the internet are ticked to begin with. Services only on
your home network aren't: showing them would tell everyone you run them.

The page is a plain file Roostack writes every minute; nothing on it runs
code.

Once you turn it on, the card will say while Roostack is adding the
page's address, and then that it's live. If another change is still going
(a service installing), this one will wait for it, so the address may say
nobody roosts there for a minute or two.

## Turning it off

**Turn monitoring off**, at the bottom of the page, will stop the checks
and their emails. Services' own health checks and the rest of "needs
attention" will continue.

## Where things are

| What | Where |
|---|---|
| Every result of the last two days, then each hour's summary | The controller's database, `/var/lib/roostack/roostack.db`, kept as long as **History** keeps things |
| Each server's readings | Read every minute on each server from `/proc`, `/sys/class/hwmon`, and each service's systemd units' cgroups (no extra software); kept in the controller's database like the checks: every reading for two days, then hourly averages and peaks |
| Where checks run from | The lab's controller, asking its own Caddy (`127.0.0.1:443`) with each address's name |
