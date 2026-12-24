# Web addresses for existing services at home (plan, 2026-12-22)

The design, approved by the maintainer on 2026-12-23 and built the same day (SPEC §8.6 has it as built). They chose the name "existing service" over "device": it's something already running that Roostack didn't install, and may be a device's own pages, one of several services on a NAS, or a container on another computer. "Device" is kept for the physical thing. Mock-ups: [docs/mockups/existing-services/](../mockups/existing-services/README.md).

## Why

Every web address Roostack serves belongs to a service it runs. A home often has others already running (a NAS's pages and its file sharing, a printer, an app in a container on another computer), and people who move from a reverse proxy to Roostack lose the addresses they gave those. Each would then need a reverse proxy and certificates of its own, or its address and port typed by hand, with a browser warning.

## Decided by the maintainer (2026-12-22)

- An existing service is **a kind of service with no containers**, not a separate list in Settings.
- It can be **public** as well as private.
- **The lab's sign-in can be put in front**, as an option, from the first version.
- Its own **certificate is accepted without a check**, and its page says so.
- **Owners only** can add one, and only at **a private address on the home network of the server that passes visitors on**, never a lab server's address.

## What people will see

- **Add a service** has a link, "Add an existing service", to a form: its name, its web address in the lab, its address on the home network (`http://192.168.1.20:8111`), and the server that's on the same network. **Check** connects to it from that server and says what answered.
- It's listed with the services as "Existing service". Its page has its addresses, who can reach it, single sign-on, monitoring, and removal. It has no backups, updates, memory, moving, environment variables, or files, and says that Roostack doesn't run, back up, or update it.
- **It starts private**, as every service does. Making it public is the same page as for any service, with one more warning: Roostack can't update it, so its maker's updates are what protect it.
- **Turning it off** closes its address, with the same page as for any service. The existing service itself isn't touched.

## How it would work

**The package.** One package built into Roostack, `existing`, not from the registry: no containers, one route (`web`), and an optional wall (`sso.forward_auth`, with `own_sign_in: true`). `pkgspec` will allow a package without containers only for this one. Its address on the home network is in the instance file (`existing: {scheme, address, port}`), so it's in the lab's settings and their backups.

**Reaching it.** The route's port is held by a small forwarder in place of a container: a socket unit and a service unit in the `roostack` user's systemd, running `systemd-socket-proxyd`, which is part of Debian's `systemd` package (no new dependency). It listens where a container's port would be published (`publishAddrs`: loopback, and the server's address on Roostack's network when it isn't the controller) and passes connections to the existing service. Caddy, the controller's proxying, serving at home, DNS, certificates, the edge, and monitoring all see an ordinary port, so none of them change.

*Checked on a VM (2026-12-22), as the `roostack` user on Debian 13:* HTTP and HTTPS with a self-made certificate; 60 requests, 30 at a time, all answered; 200 MB in 0.15 s; 1.4 MB of memory; started by the first visit and stopped when idle; one that's off is refused in 0.03 s, which will show Roostack's error page. The unit ran with `NoNewPrivileges`, `MemoryDenyWriteExecute`, and only Unix and IP sockets.

**Considered:** Caddy connecting to it directly. It works on the server at home, but the controller's Caddy would need another way to reach one behind another server, so there would be two paths to build and test.

**Existing services on HTTPS** use the route's existing `self_signed`: Caddy connects with HTTPS and doesn't check the certificate. Anyone who can already intercept traffic on the home network between the server and the existing service could read it. The page says so, as it does for one on plain HTTP.

**Websockets, large uploads, and long downloads** pass as for any service. No limit on upload size is set.

## Security

- **Which addresses:** checked by the controller when it's saved, and again by the server when it writes the units. A literal IPv4 address, inside one of the networks on that server's own cards (`labnet.HomeAddresses`), and not: a lab server's address, the server itself, loopback, link-local, Roostack's WireGuard network, or the lab's VPN. Otherwise an "existing service" could open a server's own local ports, such as the agent's or a database's, to visitors. No host names in the first version: a name could be pointed somewhere else after the check.
- **A cloud server can't be chosen:** its provider's network may be shared with other customers.
- **Public:** CrowdSec's bans, the rate limits, and the blocking of known exploits apply as for any public service. There's no list of login pages to limit strictly, since Roostack doesn't know what they are.
- **The lab's sign-in** stops everyone who isn't signed in, on public and private addresses. Apps for phones and computers that use the address (DS file, Synology Drive) can't get through it. The form and the page say so.
- **It sees the server as the visitor.** Every connection comes from the server's home address, with the visitor's in `X-Forwarded-For`. A device that blocks addresses after failed logins (Synology's Auto Block) could block the server, and so everyone, unless it's told to trust the server as a proxy. The help will say how for Synology.
- **The forwarder's port is on loopback,** like every service's, so anything running on the server can reach it. An existing service is already reachable from the server directly.

## Roostack Cloud

Cloud allows public access through roost.ac names only for services from the registry. An existing service isn't one, so I propose Roostack reports it as it does a package of your own (never its name or address): it stays private on a roost.ac name, and public works on your own domain. Nothing changes in Cloud.

## Found while building

- **Monitoring** follows the lab's sign-in as a visitor does, so a service behind it would have looked fine while it was off. The check now looks behind the sign-in, at the forwarder's port.
- **A server that's gone or being replaced:** an existing service has nothing to restore, so choosing another server on the same network is all it takes. Both pages say so.
- **The command line has no list of services,** so nothing changed there.

## Versions

This is new, so it belongs in a new series (0.3), not a 0.2 fix. The server that passes visitors on needs it too, so the form will offer only servers that have it.

## Order of work

1. `pkgspec`, `instance`, and `generate`: the package, the address and its checks, and the units, with golden files.
2. Manager and node: adding, changing, moving to another server, removing; nothing to back up or update.
3. The web pages, and the command line's list.
4. Monitoring, single sign-on, public access, and pause, tested with an existing service.
5. The help page, with Synology's trusted proxy setting; SPEC, ARCHITECTURE, and What's new.
6. On VMs: a controller at home, and a cloud controller with a server at home; private, public, with and without the sign-in; HTTP and HTTPS; the existing service off; refused addresses.
