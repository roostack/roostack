# What's new

What each **series** of Roostack releases brings. A series is a minor
version, such as 0.5: its first release (0.5.0) brings the changes below,
and the releases after it (0.5.1, 0.5.2) only fix things. Each server
installs those fixes by itself; a new series will wait until you say yes,
on **Settings → Updates and restarts** (see
[Roostack's own updates](settings/updates.md#roostacks-own-updates)).

When a new series is out, that page links here, to its section. Read it
before you update: a new series can change how things work.

<!-- One section per series, newest first, written before its first
     release (docs/RELEASING.md). Its id must be roostack-<series>: the
     Updates page links to it (osupdate.Series.WhatsNew). -->

## Roostack 0.3 { #roostack-0.3 }

What's new:

- **Web addresses for what's already running at home.** Give your NAS, a
  camera, or an app on another computer
  [an address in your lab](services/existing.md), with a certificate, and
  put the lab's sign-in in front of it if you like. Roostack will check that
  it answers, but won't back it up or update it.
- **An app's old encryption key can come with its data.** When you
  [move a service from Docker Compose](services/bring-data.md), Roostack
  will ask for the key the old one encrypted its data with, for apps that
  have one.
- **Home Assistant.** Roostack can now
  [run it on your server](services/home-assistant.md), in a virtual machine
  that it will set up and back up every night. If yours is on a device of its
  own, you can give it an address in your lab instead.

What will change when you update:

- **Several servers:** update them all. A server on an older release can't
  pass visitors on to an existing service, take an old service's keys, or run
  Home Assistant.

## Roostack 0.2 { #roostack-0.2 }

**Update soon if your lab's server is on the internet:** this release fixes
a fault that let visitors from outside reach the sign-in page of a private
service behind the lab's sign-in, and open the service if they could sign
in. They're now refused, as they should have been. Labs on 0.1 won't get
this fix until you update them.

What's new:

- **Move the lab to another server.** You can
  [make another server the lab controller](servers/controller.md), at home
  or on the internet, without reinstalling anything.
- **Replace a server with a new computer.** Roostack will
  [move everything on it](servers/replace.md) to the new one: its services,
  its backups, and its job in the lab.
- **Continue without a lost controller.** If the server that runs the lab
  is gone, [another server can take the lab over](servers/gone.md) from its
  own page.
- **Private services at home, with the lab in the cloud.** When a cloud
  server runs your lab, a server at home can now
  [serve its private services](servers/index.md) straight to your devices
  at home. They'll need to use the lab's own DNS server, Pi-hole, or
  AdGuard Home.
- **The lab's VPN through Roostack Cloud's relay.** If your public visitors
  come in through the relay, [the VPN can too](settings/vpn.md), with
  nothing to change on your router.

What will change when you update:

- **Signing in at home while the internet is down.** A server that serves
  services behind the lab's sign-in itself will let in people who opened
  them in the last 24 hours while it can't reach the sign-in page. You can
  turn this off in [Settings → Single sign-on](services/single-sign-on.md).
- **Several servers:** update them all, since each has its own Updates
  page. Moving the lab to another server needs the same release on each.

## Roostack 0.1 { #roostack-0.1 }

The first release.
