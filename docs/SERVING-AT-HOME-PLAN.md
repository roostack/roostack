# A home server serving at home with the controller in the cloud (plan, 2026-12-21)

**Decided (2026-12-21), the maintainer:** 1A, 2A, 4A, 5a and 5b as recommended; 6 as a setting, on by default (below). Built the same day: SPEC.md §10.5, "At home with the controller in the cloud".

A design for the maintainer to decide on, before any code. It extends "Serving directly", phase 2 (SPEC.md §10.5), so that a server at home serves its private routes to devices on its home network even when the lab's controller is a cloud server. (This was written before the decision above.)

## Why

Phase 2 serves a home server's private routes itself only when the controller is at home too (`manager.homeAddrOf`: it returns nothing as soon as `lab.OnInternet()`, and otherwise wants a home address on the same /24 as one of the controller's own). With the controller on a VPS, a home server's private routes all go through the VPS's Caddy, which a home device reaches from the home's public address: that's outside, so the device needs the lab's VPN even at home. A lab with a server at home and the controller on a VPS hits exactly this, with services such as Immich, Plex, and Frigate on the home server.

## What already works with a cloud controller

Nothing here depends on where the controller is, so it stays as built:

- **Certificates:** the home server's Caddy asks its own Roostack on loopback, which relays the DNS challenge over the lab API (`labnet.PathChallenge`), and the controller sets `_acme-challenge.<name>` through the lab's DNS provider, only for that server's own private names (`HomeHostsOn`). It still needs Roostack to manage the domain's records, and isn't offered with a roost.ac name. Names appear in Certificate Transparency logs (accepted in phase 2).
- **The wall:** the home server's Caddy walls its own private routes and asks the controller's sign-in page through the lab API (`labnet.PathWall`), only for its own walled services (`WalledOn`).
- **The controller's Caddy** keeps passing every private route on to the home server over Roostack's network, for the lab's VPN devices.
- **Roostack's own DNS server** can already run on a home node with the controller in the cloud (`resolver.server`); it answers nothing of its own yet.

## What would change

1. `homeAddrOf` no longer gives up on a lab on the internet: with the controller in the cloud, "home" is the server's own home network (decision 1).
2. A guard against a cloud server marked At home by mistake (decision 2).
3. DNS: the lab's own DNS server, and Pi-hole and AdGuard Home, answer the names a home server serves at home with its home address; public DNS stays as it is (decisions 4 and 5).
4. The card's sentences (below).

## Decisions

### 1. Which servers count as at home, without the controller there

**A. (recommended) The Owner's word, and the server's own network.** A server serves its private routes at home when Where on its card says **At home** (which already means "on your home network", not a relative's house: Away covers that), it reports a private IPv4 address on a real network card (`labnet.HomeAddresses`, the one on its default route first), and the controller doesn't have that same address itself (VMs behind one NAT share theirs). Each such server serves its names to its own network, at that address:
- **Several home servers on one network** each serve their own names, each at its own address, and the lab's DNS answers each name with its server's address.
- **Home servers on different networks of one home** (a second VLAN, a second router) each serve theirs. A device on the other network still reaches them through the home's router with a private address, so it counts as home.
- **A server at a relative's house** is set to Away, and its private routes go through the controller as now.
- With the controller at home, nothing changes: the server must also be on the controller's /24, as now.

**B.** As A, and also check that the home servers look like one home: they connect to the controller from the same public address. It would catch a relative's server marked At home by mistake, but it's wrong for a home with two internet connections or a server that connects over IPv6, and under carrier-grade NAT a shared address proves nothing.

**C.** The Owner types the home network (`192.168.86.0/24`) in Settings. Exact, but one more thing to understand, for a mistake A's Where already guards against.

### 2. Who reaches the private routes on the home server, and how that's enforced

The controller isn't there to judge, but it never was in phase 2: the home server's own Caddy judges each request. Today that's the firewall letting 443 in (from anyone when the server also serves public routes, else the home network), then each private site's check, which lets in only Caddy's `private_ranges` and Tailscale's part of the CGNAT range (`caddy.PrivateRanges`, from `trust.HomeRanges`), with the edge's and the relay's listener counting everyone as outside. The lab's VPN devices never count as home (`100.96.128.0/17`), and reach private routes through the controller's Caddy and its per-device checks.

Two risks are new or larger with a cloud controller:

- **A cloud server marked At home.** Some providers' private networks are shared with other customers (Linode's older private addresses, `192.168.128.0/17`, are shared by everyone in a data centre). A VPS marked At home by mistake would serve its private routes to all of them.
- **A router that rewrites visitors' addresses.** A few routers (some ISP boxes, NAT reflection in some modes) pass a port-forwarded visitor on from the router's own home address. Every visitor from the internet then looks like home, and a private name sent to the home server's public address would be served. This isn't new (a home controller has it today), but it will matter more once a router forwards 443 to a home server.

Options:

**A. (recommended) As today, plus two guards:**
- a server with a public IPv4 address on one of its own network cards never serves its private routes at home, whatever Where says, and its card says why (the same signal first-run setup uses, §6.12; the server would report it in its status);
- the home server's private sites count its default gateway (the router's home address, which the server would report) as outside. It costs nothing here: with decision 4A no home device is sent to the home server through the router for a private name.

**B.** As today, without the guards.

**C.** Narrower still: only the server's own networks (the prefixes on its network cards) count as home, not every private range. It would refuse a second VLAN at home, and it doesn't help with the router's rewriting, whose address is on the server's own network.

*Not changed:* guests on the home Wi-Fi reach private routes (as with a home controller: private means the home network), and a compromised home server can ask only for its own names' challenges and its own walled services, as now.

### 3. Certificates

No decision: the existing relay works with a cloud controller. Caddy renews from 30 days before a certificate expires, so the home's internet being down for days changes nothing. It needs Roostack to manage the domain's DNS records, else the card will say so, as it does now.

### 4. Public DNS for a private name served at home

**A. (recommended) Leave it as it would be without direct serving:** pointing at the controller (the wildcard, or the name's own record). The lab's VPN devices, and devices away from home, keep reaching it through the VPS; home devices go straight to the home server once they use the lab's DNS (decision 5).

**B. Point it at the home server's home address,** as phase 2 does with a home controller. Home devices would go straight there on any DNS (unless the router's rebinding protection drops private answers), but **VPN devices would lose it entirely**: with the controller in the cloud they connect to the VPS, which has no route to the home network. It also publishes the home's private address.

### 5. The lab's DNS at home

- **Roostack's own (`roostack-dns`) on the home server** answers each name a home server serves at home with that server's home address, and passes everything else on (SPEC §6.5.3 already says so for this case: "it answers only the names a home server serves directly"). The DNS check keeps working as now on a lab on the internet: its names are passed on and answered by the public wildcard. While the home's internet is down it keeps answering these names.
- **5a. A home server's public names too?** When the home server also serves its public routes itself (with the router forwarding 443 to it), the lab's DNS could answer those with its home address as well, so home devices don't go out and back through the router (NAT loopback, which some routers don't do), a public route's private parts work at home, and they keep working while the internet is down. **Recommended: yes**, only for names that server serves itself.
  - *Open, for the maintainer (2026-12-21):* only the public names a home server serves **itself** are in the list (as recommended), so a home server's public names, such as `photos.` and `plex.`, will be answered at home only while it serves its public routes itself, through the router's 443 forward. If they go through the VPS instead (no forward, or Served through the server that runs the lab), they won't be in the list: home devices will reach them through the VPS and the WireGuard link, and not at all while the internet is down. Answering them at home then would need the home server's own Caddy to serve those public names too, with certificates by DNS-01 as for its private names (decision 3). Options: **(i)** leave it, and serve them from the home server with the forward (recommended, for a home server that already has a forward); **(ii)** have a home server always serve its own public names at home, whichever way the internet reaches them (more certificates and Caddy sites on the home server, and a second way in to check).
- **5b. Pi-hole and AdGuard Home** today get one value, `.Lab.HomeAddress`, for a line answering the whole domain, and it's empty on a lab on the internet. Both need per-name lines: a new template value, `.Lab.HomeNames` (each name and its address), here, and a new version of each package in roostack-services using it (Pi-hole's `FTLCONF_misc_dnsmasq_lines`, AdGuard Home's rules file). **Recommended: yes, in this piece of work**, with the packages on their own branch in roostack-services. Without it, Pi-hole and AdGuard Home users at home go to the VPS for these names and are refused.

### 6. The wall, the sign-in page, and the home's internet being down

The sign-in page stays on the controller. While the home's internet is down:
- private services **without the lab's sign-in in front** (their own login: Plex, Immich's own) keep working at home, found through the lab's DNS on the home server;
- services **behind the lab's sign-in** (a walled route, or an app that signs in through single sign-on) won't open, since the home server can't ask the sign-in page;
- public services on the home server are unreachable from outside anyway.

**A.** Accept it, and say it on the card and in the help.

**B.** The home server remembers each "yes" from the sign-in page for a session (say up to 12 hours) and honours it while it can't reach the controller. Someone signed out, or removed from the lab, would keep getting in at home for that long while the internet is down.

**Decided (2026-12-21), the maintainer: both, as a setting.** Apps that sign in through the lab (OIDC) keep their own sessions anyway; this is about walled services (`forward_auth`, such as Frigate), which ask the sign-in page about every request. The maintainer: "24 hours is a useful capability - but some people might want to turn it off depending on threat model (eg: someone killing the internet to abuse existing login state)". So:

- **The setting:** Settings → Sign-in, **Signing in**, a switch: **Keep people signed in at home while the internet is down**. Help: "For up to 24 hours, a server that runs services behind the lab's sign-in will let in the people who opened them in that time while it can't reach the sign-in page on vps-1. Someone signed out or removed from the lab in that time could still get in until the server reaches the sign-in page again. Each time, the server's log will say who it let in this way." Shown while a server other than the controller walls services itself (at home, or a cloud server serving directly). Saved as a controller setting (`signin.wall_memory`, off only when `off`) and sent to servers with their assignment.
- **What's remembered:** on the home server's Roostack (the wall relay), in memory only, each walled check the sign-in page said yes to: a hash of the request's sign-in cookie and the service, with the headers the answer carried and when it was given. Never a refusal.
- **When it's used:** only when the relay can't reach the controller at all (a connection error or time-out), never when the controller answers, so a sign-out or removal counts as soon as the controller is reachable again. An answer older than 24 hours isn't used. A restart of the home server's Roostack forgets everything. As built: once a check can't reach the controller, the checks are answered from memory at once, and the relay asks the controller every 5 seconds in the background until it answers (the maintainer's choice over holding the state for a fixed time), so only the first request waits.
- **Turned off,** the relay remembers nothing, and walled services won't open while the controller can't be reached (A).
- Every request let in this way is in the home server's log, as is when it stopped reaching the sign-in page and when it reached it again. *Changed while building:* not in the activity log, which is on the controller, out of reach at that moment.

## The card (Services, on the server's card)

Drafts, in the future for what will happen:

- Serving at home with the controller in the cloud: "Devices at home that use the lab's DNS reach its private services directly, at 192.168.86.48. Elsewhere, they reach them through vps-1, with the lab's VPN."
- …while the lab's DNS doesn't answer them (each device's own DNS, or a Pi-hole without the new lines): "Devices at home won't reach its private services until they use the lab's DNS: without it, they'll go to vps-1, which lets in only the lab's VPN." With a link to DNS for your devices.
- The guard: "Its private services will go through vps-1, as this server has a public address of its own, so it looks like a cloud server rather than one at home."
- Under Details, beside the address: "While your home's internet is down, its services behind the lab's sign-in won't open, as the sign-in page is on vps-1; the others will keep working at home."
- The old "Its private services will go through the server that runs the lab, which is on the internet." goes.

## Not in this change

- The controller-at-home case: unchanged, apart from the guards of decision 2A if the maintainer wants them there too (the gateway one would refuse home devices that reach a private name through the router's NAT loopback, so it needs its own look).
- The lab's VPN reaching the home network with a cloud controller (devices have no route home).
- Several homes in one lab.

## How it would be checked

Unit tests for `homeAddrOf`, `homeProblem`, the DNS answers and the templates' value; then two dev VMs: VM1 as the cloud controller (`network: internet`, a test address), VM2 joined and At home, a service with a private route on VM2, and a client in a network namespace on VM2's home network that uses VM2's `roostack-dns`: it should reach the private route at VM2's own address, be refused from an outside address and from the gateway's address, and the controller should keep passing the route on.
