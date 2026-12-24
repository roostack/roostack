# Add an existing service

Roostack can give a web address to something it doesn't run: your NAS's
pages, a camera, a printer, or an app on another computer at home. You'll
open it at an address such as `https://nas.smith.family`, with a proper
certificate, instead of typing an address and port and clicking past a
warning.

Roostack calls these **existing services**. It gives each one an address
and checks that it answers. It **doesn't back them up or update them**, so
continue doing that yourself.

Only an Owner can add one.

## What you'll need

- **A server at home**, on the same network as the service. It will pass
  visitors on. If your lab runs on a cloud server,
  [add a server at home](../servers/index.md) first.
- **The service's address on your home network**, as you'd type it in a
  browser at home, such as `http://192.168.1.20:8111`. It has to be a
  number like this one, not a name.
- **An address that doesn't change.** In your router's settings, reserve
  the address for the device (often called a *DHCP reservation* or a
  *static lease*). Otherwise the router may give it another one some day,
  and Roostack won't find it.

## Adding it

1. On **Services**, choose **Add a service**, then **Add an existing
   service…** near the end of the page.
2. Type **its address on your home network** and choose the **server on the
   same network**.
3. Choose **Check**. The server will try to reach it and say what answered.
4. Give it a **title** and a **web address** in your lab.
5. To let only people with an account in your lab reach it, turn on **Ask
   for the lab's sign-in first** (see [below](#the-labs-sign-in)).
6. Choose **Add existing service**.

At home, it starts private: only your home network and VPN can reach it. To
change that, choose **Make public…** on its page.

## The lab's sign-in { #the-labs-sign-in }

With this on, people will sign in to your lab before they see the service,
then to the service itself if it has a sign-in of its own. You can turn it on
or off later on the service's page.

Leave it off if you use the service's **phone or computer apps** with this
address, such as Synology's DS file or Synology Drive: they can't get
through the lab's sign-in. They'll still work with the service's address on
your home network.

## Before you make it public { #public }

**Check that it asks everyone for a password.** Visitors reach the service
through your server, so to the service they all look like a device on your
home network. Some services let home devices in without a password, or can be
set to, and would then let in anyone on the internet too. Turn that off in
the service's own settings first, or turn on [the lab's
sign-in](#the-labs-sign-in). Without the lab's sign-in, you'll need to tick
that you've checked before it can be public, and the same goes for turning
the sign-in off while it is.

[Making it public](public.md) lets anyone on the internet reach it. Roostack
will block attackers as it does for any public service, but it **can't
update the service**. If a security problem is found in it, anyone could use
it until you've installed its maker's update, so:

- turn on its automatic updates, if it has them,
- use strong passwords and two-factor authentication, and
- turn on the lab's sign-in, unless you need its apps from outside.

## Settings on the service itself { #its-settings }

Every visitor reaches the service through your server, so it will see your
server's address instead of theirs. Roostack passes the visitor's own
address along in a header called `X-Forwarded-For`, but most services only
believe it from a proxy they've been told to trust. Without that, one that
blocks addresses after failed sign-ins could block your server, and so
everyone.

### Synology { #synology }

1. In DSM, open **Control Panel → Security** and choose **Trusted
   Proxies**.
2. Add your server's address on your home network. It's on the server's page
   in Roostack.
3. Save.

If DSM's page sends you to an address ending in `:5001`, give Roostack its
HTTPS address instead, such as `https://192.168.1.20:5001`. DSM does this
when **Control Panel → Login Portal → DSM** is set to redirect HTTP to
HTTPS.

### Home Assistant { #home-assistant }

Home Assistant refuses visitors from a proxy it hasn't been told about. Open
**Settings → System → Network** and, under **HTTP server**, turn on **Trust
X-Forwarded-For** and add your server's address on your home network to
**Trusted proxies**. Versions before 2026.8 have these in
`configuration.yaml` instead, as `use_x_forwarded_for` and
`trusted_proxies` under `http:`.

## If it stops answering

Its page will say **Not answering**, and Roostack will tell you as it does
for any service. Check that the service is running and that its address
hasn't changed. To give Roostack a new address, or to choose another server,
choose **Change** next to **Where it's running**.

## Turning it off, or removing it

**Turn off** will close its address until you turn it on again. **Remove**
will delete the address. Neither will change the existing service itself.

??? note "How it works"

    The server you choose listens on a port only it and the server that
    runs the lab can reach, and passes each connection on with
    `systemd-socket-proxyd`, a small program that's part of Debian. It runs
    as the `roostack` user and only while someone is using it. The web
    server, Caddy, sends visitors there.

    Roostack accepts only addresses on that server's own home network and
    never one of the lab's servers, so this can't be used to open
    something private on a server.

    If the service uses HTTPS, Roostack doesn't check its certificate,
    since services at home nearly always make their own. Someone already on
    your home network could pretend to be it, or read what passes between
    the two if it uses plain HTTP. Visitors' connections to Roostack are
    always encrypted.
