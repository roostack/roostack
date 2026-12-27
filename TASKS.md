# Roostack Tasks

What's still to do, by phase. Delete an item once it's finished, as git has the history, but keep it while something under it is still open, so the open work keeps its context.

## Phase 0: Requirements & Decisions ✅

- Deferred (post-MVP): see SPEC.md "Deferred Decisions"

## Phase 1: MVP (single node)

Order changed on 2026-09-25: coding started before the Debian 13 prototype, based on the assumptions in `docs/ASSUMPTIONS.md`. Everything marked 🟡 is written and unit-tested, but **not yet run on Debian 13**.

- [ ] **1.2 Verify assumptions on Debian 13** (see `docs/ASSUMPTIONS.md`; ⚠️ items first)
  - [ ] A7: Intel GPU (`/dev/dri`) passthrough with `keep-groups`
- [ ] 🟡 **1.6 Reconciler:** plan/apply, `roostack apply [--dry-run]` (`internal/reconcile`, `internal/state`)
- [ ] 🟡 **1.7 Proxy:** Caddyfile generation ✅ (checked with real Caddy); Caddy's image published on GHCR ✅ (below)
  - [x] **Publish Caddy's image on GHCR** (the maintainer, 2026-11-07; built 2026-11-22, SPEC §6.5): the Caddy image workflow builds it for amd64 and arm64 (cross-compiled) and prints it by digest, committed in `internal/generate/caddyimage.go`; the release checks it's published from this Containerfile; servers download it through a Quadlet `.image` unit, with no fallback. An upgraded lab's build file is removed.
  - [x] **Run the Caddy image workflow for the first time** (the maintainer: it needs the branch on GitHub), commit the digest, and make the `roostack-caddy` package public (docs/RELEASING.md): done 2026-11-22 (b00a4352), and Caddy 2.11.9's on 2026-11-28 (34ebcee0); the image can be pulled without signing in (checked 2026-12-20)
  - [ ] Check whether the image builds reproducibly (`--timestamp`, and Go's checksum database for the modules), so that anyone could rebuild it and compare digests as `verify-release` does for the packages.
  - [x] Labs move up to Caddy 2.11.9 (2026-11-28), for 2.11.5's and 2.11.8's fixes; Cloud's edge is on 2.11.7
- [ ] 🟡 **1.8 roostack-agent:** socket API with peer-credential checks; port sysctl; nftables firewall (ruleset checked with `nft -c`)
- [ ] 🟡 **1.9 Web UI skeleton**
  - [ ] Mark untested catalog packages (Immich) before release (not needed while in development). 2026-10-18: Forgejo and Immich work end to end on arm64 (ASSUMPTIONS R7), so neither needs the mark there; Immich hasn't run on amd64 yet
  - [ ] Public exposure option (after firewall + CrowdSec)
  - [ ] Wizard: SFTP destination; changing settings later from a Settings page
  - [ ] Test each DNS provider with a real account (Cloudflare done; the other six only against fake APIs)
  - [ ] **DNS records (SPEC §6.5.1)**
    - [ ] Stage 2: public records → public IP; dynamic DNS via qdm12/ddns-updater; NAT loopback check (with public exposure)
    - [ ] Stage 3: Cloudflare proxy option (CF-Connecting-IP from Cloudflare ranges only; package proxy warnings)
    - [ ] Later: CGNAT detection → Cloudflare Tunnel / Roostack Cloud relay; optional local DNS (Pi-hole)
  - [ ] Maybe later: deSEC, DigitalOcean, Hetzner, OVH, DuckDNS
- [ ] 🟡 **1.10 Backups**
  - [ ] Full-lab restore from storage at a friend's lab
  - [ ] The drive picker for another server's drives (today only its own disk is offered from the controller; its USB drives only on its own page)
  - [ ] **Later (agreed): push instead of poll.** Move to htmx 4 (if not already) and use its WebSocket support (`hx-ws`): the server sends a part when it changes. Needs change notifications from every source (systemd unit states, other servers' apply and backup status, updates, disk space)
  - [ ] **Phase 2 (agreed, don't lose): add NAS shares (SMB/NFS) from the UI**: server, share and credentials in a root-only file, mounted by the agent like a drive (nofail, automount), write check. Already-mounted shares are offered today. Media libraries' shares (2026-10-19, `internal/agent/shares.go`) already check, save the login and mount read-only: a backup share needs the same read-write, with a write check
  - [ ] **Later (agreed): rotating backup drives**: two or more drives swapped in turn, each its own destination by UUID, with the absent one's last backup shown
  - [ ] Measure restic RAM/time on a realistic photo/video dataset
- [ ] 🟡 **1.11 Maintenance coordinator + host OS updates**
- [ ] **1.14 Design system** (agreed 2026-09-27)
  - [ ] Look at the HTML emails (SPEC §6.13, "Email in HTML", 2026-10-22) in Gmail (web and phone), Apple Mail (light and dark), Outlook, and Fastmail: a notification and the test email, sent from a VM; fix what a client shows wrongly
  - [ ] The `roostack` icon in `icons.go` (a house, for Roostack's own services) could become a line drawing of the hen
- [ ] **1.17 Help site (SPEC §6.3.1)**
  - [ ] Publish it, with the website, when the Owner says
  - [ ] Maybe: let a long upload (a first backup of a big library to online storage can take days) give way to other maintenance (OS updates, restarts) and carry on afterwards; the upload is already interruptible and resumes
  - [ ] Maybe later (agreed 2026-09-30, only if needed): "Start my backups afresh", separate from changing the key: new repositories for new backups (a new master key), the new key also added to the old ones so one key opens everything, old ones deleted as they age out. Costs a full upload and double the space meanwhile
- [ ] **1.16 Code review (2026-09-29)**
  - [ ] Maybe: separate `web.Server` fields per manager area, so each test fake implements only what its pages use
- [ ] **1.18 Public access (SPEC §6.11)**
  - [ ] **Come back to (agreed 2026-09-30): CrowdSec and SSH logs** (the rootless container can't read the host's journal; the agent could pass lines on, or bans could go into nftables)
  - [ ] CrowdSec end to end on a VM through Roostack itself (needs the public switch)
  - [ ] IPv6 (AAAA) public records, for homes with IPv6
  - [ ] When a server the hub dials gets a new address, follow it (today: re-join it)
  - [ ] Each public address choosing its own way in (SPEC §10.5: a route's `entry`), after the whole-lab version
  - [ ] HTTP/3 through an edge, if Caddy gains a way to learn a QUIC visitor's address (ASSUMPTIONS Q7)
  - [x] Public ports keep visitors' addresses through the edge and the controller, for containers with `client_addresses` (2026-11-28, SPEC §10.5, ASSUMPTIONS Q15)
  - [ ] Public ports on a service's own network keeping visitors' addresses: Podman's pasta port forwarder (`rootless_port_forwarder = "pasta"`) once Debian's Podman has it
  - [ ] RustDesk's package: `client_addresses` on hbbs and hbbr, so they see visitors' addresses (roostack-services)
  - [ ] Try the report, names on hold and **Turn the relay on** with a lab against Cloud's test environment, once both sides are deployed there
  - [ ] Try a server's own tunnel to the relay on VMs against a Cloud with an edge (SPEC §10.5, "Ways in", 2026-11-24): a server's names reaching it straight from the edge while joining goes through the controller, its web ports closed to the internet, a real certificate by TLS-ALPN through the relay, its card's three states
  - [ ] A full restore from Roostack Cloud onto a fresh VM, of a lab made for it (no real DNS records), including a big service's data taking longer than an hour
  - [ ] Each other provider's CNAME, TXT and delete against a real account (ASSUMPTIONS M7; Cloudflare's CNAME and TXT seen)
  - [ ] Countries per service (Cloud's DESIGN §5 says the Owner's settings are per service), once the lab-wide setting has been used
  - [ ] Countries for the other ways in (port forwarding, the lab's own edge), in the lab's own Caddy, which could show a page saying why
  - [x] **WAF, step 1 (agreed 2026-10-06, built 2026-10-19, SPEC §6.10 item 4):** CrowdSec AppSec virtual patching, on for every public service (and the UI when public), for outside visitors. The pinned bouncer (v0.14.1) already had AppSec: its `appsec` package is built into Caddy now, sending the first 1 MiB of a body; fails open (SPEC says why), and the protection check counts AppSec. CrowdSec runs the Hub's virtual patches and generic rules, the Hub pinned to one commit (the Caddy collection with it); a changed CrowdSec file restarts it. The Owner can turn it off per service on its public access page (a red confirm, audited, `no_waf`); a package can't. The service page's **Known exploits** card and the weekly summary say what it refused; help: Make a service public → Blocking known exploits, and false positives. Tested on VM1: docs/ASSUMPTIONS.md P10, P11
    - [ ] Move `generate.CrowdSecHub` to the Hub's latest commit for each release (a step in the release checklist), checking on a VM that CrowdSec starts and blocks
  - [ ] **Encryption anyone can check (agreed 2026-10-06):** backups are encrypted on the lab with keys that never leave it; make that verifiable rather than a promise: signed, reproducible releases (anyone can rebuild the published code and get the same binary), and a help page showing where the keys live, what Roostack sends off the server (e.g. to Roostack Cloud), and how to watch it
    - [ ] The source public, so "anyone" can rebuild (the repository is private)
    - [ ] Not in Cloud's request log: what Caddy writes to Cloud's challenge server at each renewal (Caddy calls it itself; its journal is out of the daemon's reach, ASSUMPTIONS A10). To choose: Caddy's `tls` loggers to a file the daemon reads, or `server_url` through a recording proxy in the daemon (SPEC §6.6)
  - [ ] **WAF, step 2 (later):** the OWASP Core Rule Set per service, "detect only" first; package format for WAF exclusions (e.g. upload paths); choose the engine (CrowdSec AppSec loading the rules, or Coraza)
- [ ] **1.19 Labs on the internet (SPEC §6.12)**
  - [ ] Verify on a real cloud server (the Linode): the wizard, public UI and services, a private service through a tunnel, CrowdSec
  - [ ] Package ports ("extra connections") on a lab on the internet: "home network" there means the provider's network
  - [ ] Later: a warning when home DNS answers a public address with something else (SPEC §6.12)
  - [ ] **Checking from outside through Roostack Cloud (agreed 2026-10-06, SPEC §6.12):** "Check from outside now" on public-access pages (and offered after a service's public setting changes); results per service ("Reachable from outside: checked …"); a private service found reachable, or a risky port open, as a problem in the attention list and by email; the manual phone check stays without Cloud
- [ ] **1.12 Packaging:** .deb, apt repo, installer flow
  - [ ] Download progress in MB: not without a terminal (Podman 5.4.2 prints a line per layer, and has no option for progress, checked on VM1 2026-10-18); only through Podman's API socket, which Roostack doesn't run (SPEC §6.3.3)
  - [ ] **Domain optional (agreed 2026-10-06, SPEC §6.6):** a lab uses its own domain *or* a free `roost.ac` name from Roostack Cloud. Untangle the requirement:
    - [ ] The own-domain path on a fresh install with a real DNS provider (unchanged code, tested only in unit tests since the change)
    - [ ] Addresses as a primary plus (later) extra ones, in the records from the start
    - [ ] Switching to or from a roost.ac name keeps the old one too (once roost.ac addresses work); Roostack's own address there is the name itself, not `roost.`
    - [ ] To discuss: changing one service's web address (its subdomain) could keep the old name for 30 days too; today "old links stop working" at once
    - [ ] A lab whose address goes away within an old address's 30 days (a roost.ac name dropped with the link) deletes the old address's records when it ends, but doesn't keep them updated meanwhile: the records manager only syncs while the lab has an address
    - [ ] **Benched (user, 2026-10-10):** own domain, unsupported DNS provider (SPEC §6.6): challenge delegation through Cloud when linked (two CNAMEs added once: `_acme-challenge` and `*`), and port 443 as a first-class choice (TLS-ALPN-01, a certificate per name), built together. Meanwhile the help says to move the domain's DNS to a supported provider
  - [x] **Owner, before the first release:** apply roostack-cloud's `ops/tofu/releases` and put its outputs in the GitHub `release` environment (roostack-cloud `docs/RUNBOOK-RELEASES.md`) (the names `dl.`/`apt.roostack.cloud` confirmed 2026-10-18; the bucket's still to confirm): done (the `release` environment has the R2 secrets; releases up to 0.1.14 are on `dl.roostack.cloud`, checked 2026-12-20)
  - [ ] One acceptance of a new series for the whole lab (today each server's Updates page), and the order a controller and its nodes move in, once it's known what a lab API change between series needs
  - [ ] Pre-releases, if wanted: a suite of their own (e.g. `0.6-beta`) a server opts into; `build-apt-repo.sh` refuses them today
  - [x] At the first release: check that `https://dl.roostack.cloud/install.sh` and `https://apt.roostack.cloud/roostack-archive-keyring.gpg` are there (apt-publish publishes both since 2026-10-28), and install with them on a fresh Debian 13. Both are there (checked 2026-12-20), and the maintainer installed from them on a fresh Debian 13, following the website's instructions, as a demo
  - [ ] Roostack Cloud's pages could use the cloud scenes in `assets/errors` (Cloud's repository)
  - [ ] Later: HTTPS by IP address (Let's Encrypt IP certificates) for a cloud server's setup page (SPEC §6.3.2)
  - [ ] To discuss: serving the UI at `roost.<domain>` as an explicit choice instead of automatically, at home (SPEC §6.3.2 has the questions; on the internet it's decided)
  - [x] **The release key's ceremony** (the Owner): held 2026-10-27 (docs/RELEASING.md, "Record"): the key, its subkey, the public key in `packaging/keys/roostack-release.asc`, the fingerprint in the help and on Cloud's get-started page. Left: the `release` environment (a required reviewer, tags `v*` only) with the secret `ROOSTACK_RELEASE_SIGNING_KEY`, once roostack/roostack is public. Since then: the repository is public, and the environment has the secret and takes tags `v*` only (checked 2026-12-20), and the maintainer added its required reviewer (2026-12-20)
  - [ ] `registry.Status.NoRootKey` and the catalog's "no root key" message can't happen in a build from this repository now that `rootKeys` has a key; keep them (a fork, or a future empty list) or remove them
  - [ ] Pre-releases (`v1.2.0-rc.1`): the release workflow takes only `vMAJOR.MINOR.PATCH`; a Debian version would need `~rc.1` to sort before the release

## Phase 2: Multiple machines (SPEC §10, draft)

- [x] Seams (SPEC §10.7), then the two-VM prototype and labs of several servers
- [ ] Multi-machine follow-ups
  - [ ] Backups across machines (SPEC.md §10.10)
    - [ ] Try the S3 bucket check, and the help's steps for bringing back hidden backups with rclone (on Backblaze too), on a real AWS, Wasabi or MinIO bucket with a key that can't delete old versions (ASSUMPTIONS N8)
    - [ ] Scoped keys per server where an S3 provider can make them (AWS, MinIO, Wasabi session policies, as Cloud does), so a server can't reach the others' folders
  - [ ] Move other labs' backups when the offering server changes
  - [x] Move a service between machines (SPEC.md §10.10, as built 2026-09-28)
  - [ ] Renew the lab CA (20 years); nodes behind a hub that isn't the controller
  - [x] A home server serving its private routes at home with the controller in the cloud (2026-12-21, docs/SERVING-AT-HOME-PLAN.md, SPEC §10.5): At home and its own network, the cloud-server and router guards, public records left at the controller, the lab's DNS and Pi-hole's and AdGuard Home's per-name answers, the card, and walled services letting people in from memory for 24 hours while the controller can't be reached (a setting, on by default)
- [ ] **Controller move (planned hand-over), then promotion from a node's replica** ([docs/CONTROLLER-HANDOVER-PLAN.md](docs/CONTROLLER-HANDOVER-PLAN.md); decided 2026-11-30: the job moves between servers, `100.96.0.1` with it, an epoch from the lab's certificate authority, between home and the internet from the start)
  - [x] Step 1: epochs in certificates, servers following a hand-over (2026-11-30)
  - [x] Step 2: the lab's state as a bundle, `roostack controller hand-over`, tried on two VMs there and back (2026-11-30, docs/ASSUMPTIONS.md CH1)
  - [x] Taking the job back by itself when the new controller doesn't answer, the servers that followed coming back, and the new one standing down unless confirmed (2026-12-01; a forced take-back tried on VMs, CH3; the followers' way back unit-tested only, as two VMs have no third server)
  - [x] Step 4: crossing between home and the internet (2026-12-05, the maintainer: onto the internet the edge and relay go; home, the router by default, with the lab's edge or the relay offered)
  - [x] Step 5: "Replace this server" (mock-ups and the maintainer's answers of 2026-12-05 in [docs/mockups/replace](docs/mockups/replace/README.md)): the plan (`internal/replace`), its pages, the new server's backups at the old one's places, services one at a time, the hand-over for a controller (backups on its own drive don't stop it), the DNS server and VPN, the backup drive offered afterwards, and taking the old server out
  - [x] Replacing: the lab's edge as one more step (2026-12-06): to the new server if it has a public address, otherwise another cloud server or port forwarding, as the Owner chooses
  - [x] Replacing: media libraries (2026-12-06): listed on the plan with where each is and who reads it; a folder on the old server's disk copied first (as Roostack's, the agent making only the empty folder) or put there by hand; a drive added in one click once it's in the new server; a share added again from a filled-in link
  - [x] Replacing: backups other servers keep on the old server (2026-12-06): copied while they carry on, then each server switched once it isn't backing up, after copying what arrived since and `restic check`; Don't copy leaves a server's backups on the old disk; the old server's own copied only if ticked, for the new server to carry on in on its own disk
  - [x] Replacing: other labs' backups (2026-12-06): copied with their owners told (the Owner's tick), each lab's Roostack told the new server's address and a new key over its link and switching by itself (a notice and an email there), Don't copy only with a second tick; older labs marked, and the last page says who has switched
  - [x] The new server carries on in the old one's backups (2026-12-05, the maintainer): a backup folder per server (`backup-folders`), the controller's seal for a folder that isn't its own (`backup.Seal`, checked by the full-lab restore), the old server backed up first and cut off at the take-over, the drive carrying on in the old folder, and keep rules grouped by tags alone
  - [x] The lab's changes wait while a replacement runs (2026-12-05, the maintainer): installs, removals, moves, restores, updates, servers, backups' places, and the network's settings, with a banner on every page; OS updates on the servers aren't held (a reboot stops a step, and Try again carries on)
  - [x] Step 6: promotion (2026-12-06, the maintainer's choices: a page on the server itself at :8443 while it can't reach its controller, plus a command; the recovery key and an Owner's sign-in from the replica; the other servers look for the new controller; replicas hourly when changed)
    - [x] Replicas (2026-12-06): the controller's bundle as the lab is, sealed with the recovery key (AES-256-GCM, HKDF), sent hourly to each server whose copy differs; without history, sessions or sign-in tokens; with the controller's own record; tried on two VMs; a server that couldn't be reached is tried again in 5 minutes (2026-12-12, CH13)
    - [x] Taking over and following (2026-12-06): `roostack controller promote` (the recovery key and an Owner's sign-in checked against the replica), the dead controller listed as a server, the next epoch; the other servers look for it after 10 minutes of silence (`labnet.Seek`, successors in each assignment); the promoted mark in the old controller's backups (`backup.TagPromoted`); tried on three VMs (CH11)
    - [x] The old controller that can't reach its backups (on another server's disk) won't see the mark: an accepted limit (the maintainer, 2026-12-07); the page and the help ask the Owner to turn it off or wipe it
    - [x] The page on the server (2026-12-07, mock-up docs/mockups/promote): `https://<address>:8443` from anywhere, the form only after 10 minutes without the controller and with a copy, ten wrong tries an hour; a phone's width and the ten tries checked on VMs (2026-12-12, CH13); asking to wait first, with the form behind **Run the lab from *server* instead…** (the maintainer, 2026-12-13), and each refused try in the server's log with its reason and address, never what was typed; checked on VMs (CH14)
  - [ ] Known limit, not planned (2026-12-05, the maintainer: unlikely): a full-lab restore of the old controller's backup from before a hand-over brings back a lower epoch, which the other servers won't follow until they're joined again. It needs the new controller lost before its first backup
  - [x] Try a hand-over with backups (the recovery key, the controller's pruning), a lab linked to Roostack Cloud, and the lab's VPN: done 2026-12-16 (CH16, CH17, CH18, below)
    - [x] Backups and the VPN, on two VMs (2026-12-13, CH16): both servers back up afterwards, and the new controller prunes both repositories with the recovery key and the stores' admin access; found and fixed the new controller's own backups at the first controller's store still naming `100.96.0.1` (itself, now), so its backups hung
    - [x] Devices on the lab's VPN added before a hand-over at home send only the old controller's home address through the tunnel, so they stop reaching the lab's services until they're added again (CH16): the maintainer to choose what to do Done 2026-12-16 (the maintainer chose to warn and tell): each device notes what its file sends (store step 45), the hand-over's getting-ready page counts the devices that will need new settings, and afterwards each one is marked "Needs new settings" on Settings → VPN and Your account, with a note for its person under Needs attention, emailed in the Waiting group
    - [x] A lab linked to Roostack Cloud, with its relay, on Cloud's test environment (2026-12-15, CH17): the link and the relay followed the job, and a visitor through the edge reached a service on the old controller and ended the notice
    - [x] A server's backup setup cut short by the controller restarting (found 2026-12-16 on VMs: pi's started just before roostack-dev's own setup restarted Roostack) leaves the plan recorded but never sent to the server, and nothing picks it up again: the server never backs up, and its page says "the first backup will run tonight". Not about hand-overs; the controller should finish or undo interrupted setups when it starts. Done 2026-12-16: each setup notes itself in settings while it runs (`manager/setupnote.go`), and the controller undoes one a restart cut short as it starts, as a failed setup is undone, saying so on the backup's activity; it can't be resumed, as the store password is made fresh for each setup and only its hash is kept
    - [x] Public services are down for a few minutes after a hand-over to a server that has never run Caddy, while it downloads CrowdSec and Caddy (about 3 minutes in CH17): the hand-over could download them first, while the old controller still serves. Done 2026-12-16: the hand-over first asks the new controller to download Caddy and CrowdSec (`/v1/handover/images`) and waits up to 15 minutes, continuing if that fails or takes longer
    - [x] A server that joined as a node and stands down after a hand-over the old controller didn't confirm (found 2026-12-16 on VMs) is refused by the old controller ("this server's certificate isn't accepted by the lab"), so it's left outside the lab: `Become` had replaced its node certificate with a controller's, and the old controller accepts only the serial it recorded. CH3's take-back passed because the server standing down there was the lab's first controller, which has no recorded serial. Fixed 2026-12-16: `Become` keeps the node certificate aside until confirmed, and `FollowBack` puts it back; checked on VMs (CH18)
    - [x] After a hand-over, the old controller, now the server the VPN's devices connect to, refused its first links (found 2026-12-16 on VMs: "10.0.2.0/24 is already routed elsewhere on this server"): the new controller leaves the server's own home network out of what it passes on only once that server has reported its addresses, and it can't have while it's restarting as a node. Fixed 2026-12-17: the node leaves out its own home networks too (`withoutOwnNetworks`), which it always knows; unit-tested, not rerun on VMs
  - [x] Step 3, ways in (2026-12-01, the maintainer's choices): the DNS server at home and the VPN stay on the old controller (`Resolver.Server`, `VPN.Server` pinned; the DNS server can now run on any server at home), other labs' backups too; the relay's tunnel set up again on a controller without one (`cloud.relayHere`); the router's port forward named before the switch (`-router-ok`); the recovery key goes to the new controller and the old one gets a key of its own, added to its repositories first. The DNS server and the recovery key tried on VMs (CH2); the relay and the VPN not yet (need a Cloud and devices)
  - [x] Backups across a hand-over (2026-12-01, the maintainer: each server keeps its own address): `100.96.0.1` a second address on the server running the lab, the first controller's store following it to a free address, its own-disk backups made a store on it; tried on two VMs (docs/ASSUMPTIONS.md CH2)
  - [ ] The old controller's backups on a drive (or a folder outside the store's): refused for now; a store on a drive would need rest-server to serve it
  - [x] Pages (2026-12-01, as the mock-ups with the maintainer's answers): Make <server> the lab controller…, getting ready, moving, the notices, History; tried on VMs (CH3)
  - [x] The notice afterwards: until a visitor from outside reaches a public service through the new server, or for a day (2026-12-13, `handover.VisitScan` reading Caddy's access log); tried on two VMs (CH15), which found and fixed the new controller sending from its own address, so services on the old one answered 502 through it
  - [x] The old controller deletes the single sign-on client secrets and mail passwords it kept for services on other servers (2026-12-12), keeping its own services'; tried on two VMs (CH13)
- [x] Edge: public service at home routed through a cloud node (TLS passthrough over WireGuard, PROXY protocol; SPEC §10.5, as built 2026-10-11, and ways in 2026-11-24)
- [ ] **The lab's VPN through Roostack Cloud's relay** (designed 2026-12-20, SPEC §10.11; Cloud's DESIGN §5, "The VPN's port"): the relay request asks for the VPN's port (and names the server devices connect to), the lab's firewall takes UDP 51822 on the relay's interface, devices' files name the relay name and Cloud's number, and devices made for another way in are marked as needing new settings. Cloud's side in its own TASKS
  - [x] Roostack's side (2026-12-20, SPEC §10.11): `RelayRequest.VPN` and `Relay.VPNPort`, devices' files at the relay's name and port, UDP 51822 on `roostack-relay`, devices whose file connects elsewhere marked (store step 46); only while devices connect to the controller at home
  - [ ] Cloud's side (its own TASKS), then a phone through an edge on VM3
- [ ] Failover: cold standby first
- [x] Who counts as home on the network (security review of 2026-10-16: H3, H4, M23; SPEC §6.10 item 1)
  - [x] People's devices on Roostack's network: superseded by the lab's VPN (SPEC §10.11, built 2026-11-11). Devices are a trust class of their own (`trust.People`), never home; each reaches the home's other devices only with its "The home network" box ticked, where the Owner allows it

## Service registry (SPEC §8.3, mostly decided 2026-10-13)

- [x] **The key ceremony** (the Owner): held 2026-10-27 (docs/REGISTRY-KEYS.md, "Record"): root and signing keys, `keys/` committed to the registry, the root public key in `internal/registry/rootkeys.go`, the `publish` environment's secret. Left: GitHub Pages, the DNS record and the workflow's variables (after the first release), then `roostack registry check`. Until then labs can't fetch the real registry. Done: the registry is on GitHub Pages at `registry.roostack.cloud`, the workflow's variables point at 0.1.14, and `roostack registry check` reads its signed index (46 packages, checked 2026-12-20)
- [x] Publish release binaries (the Owner, 2026-10-14: soon): the registry's Publish workflow downloads a release's linux/amd64 `roostack`, pinned by SHA-256 (`ROOSTACK_BINARY_URL`, `ROOSTACK_BINARY_SHA256`). The release workflow makes it (2026-10-18): `https://dl.roostack.cloud/releases/<ver>/roostack-<ver>-linux-amd64`, its SHA-256 in that release's `SHA256SUMS` (docs/RELEASING.md); waits for the first release. Done: releases up to 0.1.14 (2026-11-30), which the registry's variables name
- [ ] Offer versions other than the newest (an older one, to match another server or for a downgrade), fetching them on demand
- [ ] Code owners for community packages, when they open: each package's folder gets its maintainers from its `registry.yaml` (`registry.yaml` itself stays the registry maintainers'); a check in `registry index -check` that CODEOWNERS matches
- [ ] Website (roostack-cloud): `services.ts` licences use deprecated SPDX ids (`AGPL-3.0`); Immich's is `AGPL-3.0-only` (its notice names version 3 without "or later"). Moot once the facts come from the index
- [ ] Community packages: who maintains it and when it was last reviewed, and the tier text ("Roostack checked how this is set up; the app itself is made by …"), on the install and service pages (SPEC §8.3.4)
- [ ] Packages in the registry could add `about.releases` (roostack-services; needs `requires.roostack` of the release that knows the field)
- [ ] Updates: an update to a new image (the download first): still tried only with new versions of the same image
- [ ] Updates: offer a fix on the installed line when the newest version is a major the policy doesn't take (the fetcher keeps only the newest version)
- [ ] Updates: ask for a setting a new version requires (today such an update is blocked, with a sentence); `upgrade` hooks and migration steps (SPEC §8.1 Future)
- [ ] **Update bot in the registry** (SPEC §8.3.8, docs/REGISTRY-UPDATES.md): hourly upstream checks, pull requests, CI that installs and health-checks (and backs up and restores) each update, auto-merge for official patch releases and rebuilds (the Owner, 2026-10-28)
  - [x] Finding and proposing (2026-10-28): `roostack registry updates` (`internal/registry/updates`; `imagecheck` lists tags and resolves a tag's digest) finds a new app version or a rebuilt image for each package's newest version and writes the revision; the registry's Updates workflow (`updates-workflow` branch in roostack/services) opens a pull request for each, and `updates.yaml` holds each package's rules (Forgejo on its 15 line, Plex's build-hash tags). Rebuilt images, found at the first Publish (HedgeDoc's), are its rebuild half. Tried against the real registry: 16 updates; two written passed the full check
  - [x] Release 0.1.1 with `registry updates`, point the registry's binary variables at it, then merge `updates-workflow` (after `registry-and-watcher`): done; the registry runs `updates.yml` with 0.1.14 (checked 2026-12-20)
  - [x] The update test (2026-11-07, roostack/services#104, docs/REGISTRY-UPDATES.md): a Debian 13 VM installs the released Roostack and the version labs have now, then backs up, updates through the service's page, and restores. Tried locally on Uptime Kuma and Forgejo, and a broken revision fails it; not yet run on GitHub's runner
  - [x] A test-only lab address (2026-11-17, SPEC §6.6 "A test address for throwaway labs"): `sudo roostack test-address` gives a throwaway lab `lab.localhost` with Caddy's own certificates, so the update test can install packages that need the lab's own sign-in (Outline) again; the registry's test uses it once a Roostack release has the command, and says "not tested" on an older one
  - [x] Versions that aren't major.minor.patch (2026-12-27, SPEC §8.3.5): leading zeros and a fourth number are read, `versioning: date` keeps a new year from being a major version, and the bot finds a two-number release after a three-number one
  - [ ] After the next Roostack release: point the registry's binary variables at it, then add `versioning: date` and the new `requires.roostack` to PhotoPrism, Actual Budget, Memos, Papra, BookStack, and Pi-hole
  - [ ] The dev VM's test address in a browser on the Mac: it needs the Mac's port 443 forwarded to the VM's, which macOS lets an ordinary user do only on every network interface (checked 2026-11-17), so a `pf` redirect on loopback, run with sudo, or a browser's host-mapping flag
  - [ ] Containers trusting Caddy's root on a test address, for signing in to apps end to end on a test lab (the maintainer, 2026-11-17: later; SPEC §6.6)
  - [ ] **Soon (the maintainer, 2026-11-07): turn on auto-merge of official patches and rebuilds.** Built (`.github/update-merge.sh`, needing no repository settings). Once the update test has passed on a few real bot updates, the maintainer sets the variable `UPDATES_AUTO_MERGE` to `true`
  - [ ] A pull request's check asks the image registries only about the versions it adds (`roostack registry index -check -only …`, or skipping unchanged versions): the first run's 16 pull requests checked every image at once and ghcr.io answered 429 for three (2026-10-29, passed on re-runs); meanwhile the bot could open them a couple of minutes apart
  - [ ] The bots as a GitHub App (pull requests and commits from "roostack-bot", no expiring token, this repository only) instead of `WATCH_TOKEN`, a personal token that makes them appear as the Owner
- [ ] "Follow upstream" per service at patch or minor (SPEC §8.3.8): package `updates:` tag pattern, the resolved digest kept in the lab's state, health check and roll back to the previous image, the explanation where it's chosen; withdrawals by image digest
- [ ] Registry settings (the Owner): create the team `@roostack/registry-maintainers`, and protect `main` (pull requests, the Publish check, reviews from code owners)
- [ ] Package editor: deploy roostack.cloud's `/package-editor` (the roostack-cloud branch above, then `ops/site-deploy.sh`; the Owner)
- [ ] Package editor: render templates in the browser too (Go's validator as WebAssembly, the Owner to decide), and a preview of the generated files
- [ ] Package editor: look up an image's digest and processors from Roostack (`imagecheck`), since the browser can't
- [ ] Package editor: open a package already added (Your own) to change it; Compose `profiles` as `when:` and a setting; `extends` and several Compose files
- [ ] Package editor: its table of the registry's apps (sign-in paths, licences) is a copy (suggest.js `known`, 2026-10-20); generate it from the registry's index when the editor runs in Roostack
- [ ] The guide's "Update it" step, once service updates (SPEC §7) can move a service to a new package version; `roostack package new <name>` (SPEC §8.3.7), if copying a registry package proves awkward
- [ ] Website (roostack-cloud repository): every package under `/services` (heroes first, a page each at `/services/<name>`) built from the index; `services.ts` facts move into packages' `about:`

## More services (the Owner, 2026-10-18; SPEC §8.1 "More services")

Packages go to the registry (`roostack/services`), each checked with `roostack validate` and tried on a lab (install, a backup, a restore, removal) before it's committed.

- [x] **Existing services** (SPEC §8.6, docs/archive/EXISTING-SERVICES-PLAN.md): web addresses for what's already running at home, for 0.3. Built 2026-12-23
- [ ] Needs Roostack support, a session each: Frigate (and Viseron), Pi-hole, Home Assistant
- [ ] Cal.diy: heavy, and its README says personal, non-production use; decide with the Owner
- [ ] **Before go-live: every placeholder logo replaced** with the project's own, once its terms allow it or the project agrees (each package's file says why it has a placeholder)
  - [ ] 18 replaced on 2026-10-28 (roostack/services, each registry.yaml says where from); Plex's guidelines allow its logo with a trademark notice on the service's page, PhotoPrism's as fair use without implying affiliation or endorsement (the registry page's footer says so). Left: Ghost and HedgeDoc, whose terms ask for permission: ask each project, or keep the placeholder
  - [ ] A project's notice in Roostack itself (Plex asks for "Plex, the Plex Play logo and Plex Media Server are trademarks of Plex and used under a license" on the service's page): the registry's page shows it from its `notices.json`; Roostack's install and service pages could show it too, from a package field (`about.notice`: pkgspec, the editor's check.js, the help's package format) and a new Plex revision once a release knows the field
- [ ] **Media libraries** (design locked 2026-10-19 with a mock-up, SPEC §8.1 "Media libraries"): libraries per server (drive folder, share, or a folder on the server), chosen per service, read-only and not backed up, `ro,rslave`; "read as owner" through idmapped mounts
  - [ ] The move page naming libraries the service reads that its new server lacks
- [ ] **Bringing in an app's data with more schemas** (found building `schemas:`, 2026-10-30): the import page's dump command and loading cover a database's own schema only, so Seafile's data from a Compose setup would lose `ccnet_db` and `seahub_db`; its dumps would need their old names mapped onto Roostack's (`<database>_<schema>`)
- [ ] **Check ASSUMPTIONS I3 at the first MySQL or MariaDB pin change:** a service with real data, updated across the major version
- [ ] **A setting's `warning:`** (SPEC §8.1 "Configuring a service"): in pkgspec and validate, shown beside the option at install and in the service's settings, in the warning colour; then move HedgeDoc's Libravatar warning from its description into it (a new package revision)
- [x] **A server's saved assignment runs install hooks again after a restart** (found building "Public addresses wait for setup", 2026-10-30): a server other than the controller saves the last assignment it was sent with its `set_up` list (`assignment.json`, only the secrets are dropped) and takes it again when Roostack starts, so a restart before its next assignment marks those services' setup pending again: their hooks run again (they must be safe to re-run) and their `install_value` settings (Papra's and Linkwarden's sign-ups) go back on until the hooks succeed. Their addresses stay public meanwhile, as the controller already knows the setup succeeded. Fixed 2026-12-13: the saved copy drops `set_up`, as it drops the secrets; a setup a restart interrupted still continues, since the node's database keeps each setup's progress; checked on VMs (CH14)
- [ ] **Kan** waits on upstream and Roostack: its web image has no version tags since 0.2.1 (only `latest`/`main`), and its migrations run in a separate one-shot container (`kan-migrate`), which packages can't declare. Revisit when Kan tags its images; a one-shot container type ("init" containers run before the service starts) would help other apps too
- [ ] **Generated secrets in other formats**, if more Laravel apps come (Lychee's `APP_KEY` wants "base64:" and standard base64; its package converts Roostack's URL-safe value in a shell wrapper)
- [ ] **Outline's package waits for Roostack 0.1.4** (`sso.required`): release it and move the registry's binary variables first, or Publish will refuse it for a field it doesn't know
- [ ] **A big image with `keep-id` could run out of time on its first start** (ASSUMPTIONS B3b): only a package that stays on `keep-id` now (B3): a config file, libraries, or a device. Docmost took 12 of the 15 minutes `TimeoutStartSec` allows on a dev VM. Measure on a real NUC and an SD card; then either allow more, or have the install's step say what it's doing (the page shows only "Starting")
- [ ] **Wiki.js 2 to 3:** try the export and import in help's "Moving from Wiki.js 2 to 3" on real content (not tried yet), and a Member signing in to Outline, BookStack and Wiki.js 3
- [x] **Walls for other apps with their own sign-in** (the maintainer, 2026-11-07; SPEC §5.2; roostack/services#105): Docmost, Lychee, PhotoPrism, ProjectSend and Uptime Kuma. The maintainer left out Jellyfin, Plex, ntfy and Radicale, which are used mostly through apps that can't pass a wall, and Ghost, a public site
- [ ] **Images whose digest goes away** (HedgeDoc, found 2026-11-06; the maintainer chose 2026-11-07): digests stay pinned. A gone image now stops only its own package (done, SPEC §8.3.3). Still to build: rebuilds that merge by themselves, through the update test (docs/REGISTRY-UPDATES.md). Mirroring such images in the registry's own namespace is only for if more projects behave this way.
- [ ] **Publishing the new packages:** Papra, Linkwarden, Paperless-ngx, Mealie, Lychee, Ghost, PhotoPrism, Jellyfin, Navidrome, Plex and Vaultwarden 1.37.4-roostack.2 use `install_value`, `databases.<name>.url`, `.Lab.TimeZone`, colons in paths, `client_ip_header`, `mysql`, `mariadb` or media libraries, so they wait for a Roostack release with them (the registry's Publish workflow checks with a pinned release)
- [ ] **Action hooks' 2-minute limit** interrupts only the command's own process, not processes it started (ASSUMPTIONS Y2). Scheduled tasks restart their container after a timeout (SPEC §8.1); decide with the maintainer whether an action should too, or say so on its page
- [ ] **Seafile's package** uses scheduled tasks (`on: schedule`, SPEC §8.1) for its garbage collection, so it waits for a Roostack release with them too, named in its `requires.roostack`
- [ ] **Forgejo 19 (the next LTS, April 2027):** the package stays on the 15 LTS line (v17.0.0 had an upstream "don't upgrade" warning on 2026-10-18, and 16 ends 2026-10-29)
- [x] **Extra environment variables per service** (the Settings page's Environment variables card, Owner only): plain or secret, in rows or as text with a check before saving; the package's own variables refused; kept in the instance; a link to the app's list (`about.env_docs`) (2026-11-16, SPEC §8.1)
- [ ] `about.env_docs` in the registry's packages configured by environment variables (Forgejo, HedgeDoc, Immich, Outline, Vaultwarden, …), so their Environment variables card links to the app's list
- [x] A package's commands (`Exec=`) escape `$` as environment values do (2026-11-16; no registry package writes `$$`, so none changes; SPEC §8.1 "`$` in commands")
- **Config files a package declares** (`config_files:`, SPEC §8.1)
  - [ ] Editing in the browser, with Frigate and Home Assistant: the Owner's version kept in the instance, a syntax check, the app's own check, the previous version kept, restart on save; a code editor library only if chosen with the Owner
  - [ ] More block formats when an app needs one (shell-style env files, where a later line wins too)
- [ ] **Frigate**: its package (2026-11-17: Intel graphics, shared memory, its own login on 8971 through `self_signed`, a revealed admin password) is in `roostack/services` branch `claude/new-packages`; still to come, devices beyond Intel graphics (Coral and other USB accelerators). Single sign-on tells Frigate who signed in (2026-11-17: a YAML block sets `auth` and `proxy` in Frigate's own `config.yaml`, SPEC §8.1)
- [x] **Pi-hole** (2026-11-17): port 53 through `outside_port`, for the home network and VPN devices, never public; each device's own address through `client_addresses` (SPEC §8.1); its package is in `roostack/services` branch `claude/new-packages`
  - [x] AdGuard Home (2026-11-17, SPEC §6.5.2): set up by its install hook, the lab's names from a list Roostack writes; package in `roostack/services` branch `claude/new-packages`. Later: its DNS over HTTPS and TLS
  - [x] The lab's DNS server (2026-11-17, SPEC §6.5.2): automatic (Pi-hole once installed), each device's own, or an address; VPN device files name it where they reach it; servers can choose it too; Pi-hole answers the lab's names with the home address
- [ ] **RustDesk from outside the home** (the maintainer, 2026-11-17: "we need to go ahead with this"): raw TCP and UDP ports through the lab's own edge, and through Roostack Cloud's relay (Cloud's DESIGN)
  - [x] The edge's firewall sends public package ports on over WireGuard, by the controller to a server at home, same numbers (SPEC §10.5; checked in network namespaces, ASSUMPTIONS Q14)
  - [x] Making a port public in the UI (the Owner's), and a name of its own for a service with no web address, with a public DNS record (SPEC §8.1, "Public ports")
  - [x] Roostack Cloud's relay: decided 2026-12-20 (the maintainer) that it won't carry service ports, only web addresses and the lab's VPN (SPEC §10.5; Cloud's DESIGN §5 keeps the set-aside design). RustDesk from outside the home is through port forwarding or a cloud server in the lab
  - [x] While the lab is relayed, a public port's card says it needs port forwarding or a cloud server in the lab, since the relay won't carry it (SPEC §8.1, §10.5; 2026-12-20)
- [ ] **Home Assistant** (docs/HOME-ASSISTANT-PLAN.md; the maintainer chose every recommendation, 2026-12-25)
  - [x] Stage 1: guided set-up for one on a device of its own, and a check that it trusts the server (SPEC §8.6). Built 2026-12-25
  - [x] Stage 2: Home Assistant OS in a virtual machine Roostack sets up and backs up (SPEC §8.7). Built 2026-12-25, and tried on a dev VM (ASSUMPTIONS ES5)
  - [ ] Try it on a real mini PC with a real Zigbee stick, a phone's app, a network with several access points, and a backup made just after Home Assistant restarts. 0.3.0 won't wait for this (the maintainer, 2026-12-25)
  - [ ] In that trial, measure what each night's backup adds over a few weeks, an update included, then decide whether to back up only its data (the plan, "Whole disk or only the data")
  - [ ] Stage 3: reaching services on the same server, a warning when a public one is out of date, moving it to another server, and ARM
- [ ] **Monitoring** (design locked 2026-10-19, built the same day, SPEC §6.15): Roostack's own checks every minute from the controller, history in SQLite, alerts through "needs attention" and the notifier, a public status page Roostack writes. Gatus was tried on VM3 and set aside (SPEC)
  - [ ] Wording: the Owner doesn't like it yet (the status page's subtitle, the uptime card); revisit with them before or while building the pages
  - [ ] Check on a lab with a real address (ASSUMPTIONS U4): a real certificate, the status page through an edge and Roostack Cloud's relay, its DNS record
  - [ ] When a service is removed, forget its checks' history (`store.ForgetMonitorCheck`; own checks already do); until then it goes with History's limit

## ARM64, then Raspberry Pi (ARM64-PLAN.md)

- [ ] **Phase 1: general ARM64** (Debian 13 arm64 on UEFI machines, SPEC §3.1; decided 2026-10-13)
  - [ ] End to end on the arm64 VM: see ARM64-PLAN.md 1.6 for what's done and left
- [ ] Phase 2: Raspberry Pi OS (needs a Pi 4 and a Pi 5)
- [ ] Phase 3: hardware checks (SD card, memory, heat, power, clock)
- [ ] Phase 4: labs mixing PCs and Pis
  - [ ] Try it on a real mixed lab: an amd64 VM and an arm64 VM joined, a package built for one only (a test-signed registry), installed, refused on the other, moved
- [ ] Older Pis (3, Zero 2 W): measure Roostack's own memory use in a 1 GB arm64 VM, then decide (ARM64-PLAN.md Decision 6)

## Security review of 2026-10-16: restore integrity (restore-integrity, 2026-10-17)

Changes to the lab ↔ Cloud contract (`cloudapi`) made with Roostack Cloud's side.

- [ ] **Not yet taken up from the review** (2026-10-16; the review is docs/REVIEW-2026-10-16.md in roostack-cloud):

## Browser check of the review's pages (browser-check, 2026-10-17)

Every page the two review rounds changed, in Roostack and Roostack Cloud, at 1280 px and 375 px, light and dark (the list is in the session's report). Fixed: phone-width overflow (Needs attention, the link code under "Setting up …", the disk key, long buttons, the page header, copy boxes), wording (the junk items and page, the restore page, the rollback check), and Cloud's login wording and console layout. Not fixed here:

- [ ] Checked only through the web tests' fakes, not on a real lab (they need Backblaze, a versioned S3 bucket or a second server): the plan's delete notices, Change the key, the lost main backup after a server left, the Servers page after removing a server, the junk page with reports, the restore page with several labs in Roostack Cloud, the two-factor prompt for Admins on a public UI, the install page on a lab on the internet, the SSH passwords warning (VM2's sshd already refused passwords)

## Forms (the Owner, 2026-10-19: "a lot of forms within Roostack are long lists of inputs")

- [x] **Add a media library** as one form (SPEC §8.1): a segmented control for where it is (drive, folder on the server, network share), folders chosen in a dialog (the folder picker), name, services and the readability check on the same form. Mock-ups: [docs/mockups/media-add/](docs/mockups/media-add/README.md) (2026-10-19, direction A; new components in the gallery's Choosing section; the agent now counts a folder's own files and leaves Roostack's own folders out of a server folder's list. Tried on VM3 in the browser, desktop and phone, light and dark: a drive's folder chosen in the dialog, a folder on the server, SMB and NFS, a name already taken, a library added and removed)
  - [ ] VM3's second server (roostack-test, a Linode) runs a Roostack without the media library API, so its add page fails (it did before too); update it when convenient
- [ ] The rest, from a look at each in the browser on VM3 (2026-10-19). New controls this would use: the segmented control and folder picker (above), a **toggle** for on/off settings that save with their form (a styled checkbox: still a checkbox without scripts), **fields side by side** (two to a row, one under another on phones), a **short input** for numbers and ports, a fixed **unit** after a number (`.with-suffix`, as the domain), and the existing `<details>` for rarely used fields.
  - Fine as they are: Updates and restarts (radios with notes, the time as `select.inline`), setup's SSH step (choices with consequences each need their note), the address choice, the backup plan's chooser tiles

## Bringing your own data, and moving from Docker Compose (SPEC §8.4, decided 2026-10-20)

- [ ] Measure a real move's timings on real hardware (W8), check a share bound at its own path through a NAS restart, and check the reconnect restart doesn't fire at boot
- [ ] Warn when Docker runs on a Roostack server (its published ports get past Roostack's firewall, W7)
- [ ] Bringing data in, still to try (ASSUMPTIONS W12): a share as the source, a MariaDB dump, an import onto a node, a drive read as its owner; the reconnect watcher when Roostack restarts between the unplug and the replug (it notes what's there at start, so the service stays blind until restarted: compare the container's start time with the mount's?)
- [x] Bringing data in: the old app's encryption keys (2026-12-23, SPEC §8.4, "The old app's keys"), found planning the maintainer's own move
- [ ] The registry, once 0.3.0 is out: `import:` on Outline's `secret_key` (hex) and BookStack's and Lychee's `app_key` (base64), with `requires.roostack: "0.3"`
- [ ] Bringing data in, small things seen on the way: the restart after a library's drive comes back isn't in History or on the service's page; "On the old machine" box's `pg_dump` command breaks inside `--format` on a phone; the old setup's choice (docker inspect, Compose file, Neither) wraps Neither onto a line of its own on a phone; `Made by Plex, Inc..` (a doubled full stop on the service page, where the maker ends in one)
- [ ] Bringing data in, later: leaving subfolders out of a copy ("Leave out…" on a row); a dump uploaded through the browser; plain SQL and `pg_dumpall` (Immich's nightly backups); a check that warns about Docker found on the server (ASSUMPTIONS W7); the import's check and copy logs from another server on the page (only its progress shows there now)
- [ ] Later: a dump uploaded in the browser, plain SQL and `pg_dumpall`, another machine over SSH, a storage hint in the package format, help pages for Jellyfin, Vaultwarden, Navidrome

## Bringing photos into Immich from other platforms (SPEC §8.5, decided 2026-10-21)

- [ ] Photo migration, still to try (ASSUMPTIONS X10): a share as the source, real videos and HEICs and a Live Photo pair (make them with Immich's ffmpeg for `maketakeout -videos-from`), a real Takeout's localised names, a library over 50,000 photos, the time zone shown for a sidecar-only date, the emails with a mail server, amd64
- [ ] Photo migration into an Immich on another server: the node's photo calls over the lab API (as `importwire.go` does for §8.4); refused with a sentence until then
- [ ] **Open, the Owner's call:** immich-go's catalogue patch (frees each folder's once handled: live data at the end −25%, peak unchanged): carry it, offer it upstream (PR prepared, not sent), or neither
- [ ] Upstream ideas for immich-go's memory, if offered: a slimmer record of the account's assets (ID, checksum, name, date, size), finished tracker records dropped, a resume record so a carry-on doesn't re-read what's done
- [ ] Photo migration where the export is (decided 2026-10-21): immich-go on the server the drive is in, or Immich's for a share or folder, reaching Immich over the lab network, with "Immich on another server" below
- [ ] `maketakeout`: a fake `.psd` is expected to be left out, but Immich takes `.psd` files: list it as an asset, or make it something else
- [ ] Separately (SPEC §5.2, later): "Sign in with single sign-on" on Roostack's own login page, so the sign-in page's link needs no second sign-in
- [ ] The first version: Google Takeout and a plain folder, from a drive, share or server folder; tested on VM 1 with a synthetic Takeout (§13)
- [ ] Straight after: Apple's privacy export (and a Mac's export as a plain folder)
- [ ] Before shipping: immich-go's next release (this week's Live Photo and resume fixes)
- [ ] Later: an upload share (Samba), the Locked Folder and trash, Flickr and Facebook, cloud drives, PhotoPrism, the pages on the sign-in site too, a queue of imports

## Code quality review (2026-10-21)

The review of both repositories is [docs/QUALITY-REVIEW-2026-10-21.md](docs/QUALITY-REVIEW-2026-10-21.md); IDs refer to it.

- [x] The Owner decides the rest of the review's §12 questions and agrees the plan (§11). All decided on 2026-10-22 (§12, "Decided")
- [x] CLAUDE.md's writing rules: the Owner's tense rule (2026-10-22), in batch 1e
- [x] Wave 0: the behaviour fixes found in passing (§2), all approved by the Owner on 2026-10-22 (P3 with its agreed wording, P9 in UTC); each finding's status, with its commit, is in the review
  - [x] Roostack's: P3–P7, P12, P13, P15, P16 (2026-10-22)
  - [x] Cloud's: P1, P2, P8–P11, P14 (2026-10-22, roostack-cloud branch `claude/wave0-fixes-177bbd`, merged)
  - [ ] P3's follow-up: check a failed move through a backup on two VMs (only fakes so far)
- [x] Wave 1: the parallel batches 1a–1j (§11), all merged by 2026-10-22; the review's §11 "Wave 1 status" says what each did
  - [x] 1a–1e here and 1h–1j in Cloud, merged into both `main`s on 2026-10-22
  - [x] 1f (CI, staticcheck, generated files, flaky tests) and 1g (the editor), merged on 2026-10-22
  - [x] S10, one capability convention on `Node` (batch 1c's follow-up), merged on 2026-10-22
  - [x] Cloud's reconciliation after 1h's move to `internal/ui`: the sync scripts' and mock-ups' paths, the design copy re-synced and checked, the docs (batch 1i's follow-up), merged into Cloud's `main` on 2026-10-22; Cloud's editor copy reads 1g's `scripts.json` (merged on 2026-10-22, pinned at Roostack `f27115b`)
  - [x] Moving a service back to the controller with "copy directly" hung (found by 1c; on `main` before wave 1): the import now reads each tar stream to its end (2026-10-22, SPEC §10.10). Checked on VMs 5 and 6: Vaultwarden there and back, with its data
  - [ ] T1's later step: split `agent` into portable wire types and client, and the Linux server
  - [ ] Turn on GitHub's private vulnerability reporting in the repository's settings when the repository goes public: GitHub offers it only for public repositories (the maintainer, 2026-10-23). SECURITY.md names it beside `security@roostack.cloud`, which works until then
  - [ ] `web.NewServer` could take `Node` as an argument too (always set in production; not in S1's decision)
  - [ ] `li.card.service` in app.css is unused (not on §9's list)
  - [ ] The media library form doesn't trim a share's server and path, as the photo and import steps do
  - [ ] `importBrowsePage`'s "Use …" label trims a leading "." from folder names (`TrimPrefix(rel, ".")`)
  - [ ] Right after saving a server's restart policy, its page shows the old hour until a reload a few seconds later (on `main` before wave 1)
  - [x] D3 (wave 2): `store.FormError` was a fifth "error a person can fix" type; all five are now `usererr.Error` (2026-10-22)
  - [ ] `AdoptBackupRuns` and `backup_runs.destination` exist only for runs from before repositories were recorded: pre-release aids that could go (a behaviour change, the Owner's call)
  - [ ] Wave 4g: "the Owner" still means the maintainer in many older SPEC, TASKS and DESIGN entries ("the Owner's choice"); SPEC's top note explains it
- [x] Wave 2: the shared helpers (§11), merged by 2026-10-22
  - [x] P5's follow-up: one parser for the `# Added by Roostack:` blocks, with typed tag constructors (the edits share `editFstab` since wave 0, and `/etc/fstab` is replaced in one step since 2026-10-22, SPEC §6.1 "Editing `/etc/fstab`"); done on 2026-10-22: `fstabBlocks` and the `tag` type in `internal/agent/fstab.go`
  - [x] D1: the atomic writes of files that aren't private (0644: generated files, the status page, the registry's, `labnet`'s certificates, the agent's sysctl, firewall and SSH files) and the key hints use `fsutil.WriteFile`, and the streamed copies (`labrestore`'s database, `node/importcopy.go`'s dumps) `fsutil.CopyFile` (2026-10-22). Wave 0 (P7) moved every private (0600) and 0640 file to `fsutil`. Left as they are: the files SQLite's `VACUUM INTO` and a dump command write, which go through their own temporary file and rename
  - [x] D4: one tested `fsutil.Within` in place of both `within` helpers and the inline checks; `manager` and `node` check service IDs with `instance.ValidName` and package names with `pkgspec.ValidName`; the agent's looser `serviceName` says why, and a test keeps it and `whoName` in step with their owners (2026-10-22)
  - [x] D5: one copy each of `oldContainer` (`importer.Setup.Container`), the random password (`labnet.NewPassword`), `FstabUnescape`, `HostOnly`, the remote headers and the folder roots; `authkit.HashToken`, `cmp.Or`, `slices.Contains` and `trust.CGNATRange` called rather than copied; certificate serials left to `x509`; no `rand.Read` error checks (2026-10-22). The two `printable`s stay: one shortens text for an error and marks control characters, the other drops them from a drive's label
  - [x] D6: `Paths.ServiceDataDirs`, `DatabaseFile` and `SetupTokenFile` (the setup pages name the file from it); `internal/destination` parses and writes `kind:id` references for `manager` and `web`; `Instance.HostOr`; the agent's `SystemBackupDir` says why it's fixed, and a test keeps it equal to config's default (2026-10-22)
  - [x] D7: `store.GetJSON[T]` and `PutJSON`, which return errors, in place of `node.loadSetting`/`saveSetting` and the hand-written copies in `node`, `manager`, `osupdate` and the status page's choices (2026-10-22). Left: `osupdate.Resume` (it tells a value it can't read from one it can't parse) and the backup fence (its own parser)
  - [x] X4: `authkit`'s `SealFor`, `OpenFor` and `IsSealed`, binding a secret to its owner as GCM's additional data; Cloud's `totpseal` uses them and still opens its two older forms (2026-10-22)
  - [x] X7: `cloudapi.Routes`, each lab route's method, path and rules; Cloud's `TestRoutes` checks its routes against it both ways, and Roostack's fake Cloud follows it, with the backups choice while suspended and the per-lab write limit (2026-10-22)
  - [x] X1: `internal/units` is now the public `units`, with `AsSold` ("128 GB", "under 1 MB", "nothing") beside `Bytes`, so Cloud's four size formatters and its `thousands` are gone: its portal and storage emails use `AsSold`, its admin console and command line `Bytes` (2026-10-22). Roostack's output is unchanged
  - [ ] The maintainer's call (X4): reseal Cloud's `bound1:` two-factor secrets into `SealFor`'s form when next used, as unbound ones are, so the old form can later be refused like `refuse_unbound`
  - [ ] When Cloud answers a certificate renewal with 429 (too many changes), the lab records it as "couldn't reach Cloud", so its page would wrongly say Cloud can't be reached (found by X7; only a lab stuck in a loop would hit it)
  - [ ] `TestRequestLogLeavesOutSecrets` sometimes fails under load: a background name claim writes state after the test has removed its temporary folder
  - [x] D8: `internal/sleep` (`For` and `Every`) for the "every d until ctx ends" loops and the waits that give up when ctx ends; transient units named after what they run (`roostack-restic-…`, `roostack-podman-pull-…`), not all `roostack-backup-…` (2026-10-22). Left as they are: loops that also wait on a channel of their own (a wake-up, a stop, a release) and the timeouts
  - [x] D2: `internal/words` (`Capitalise`, `And`, `Or`, `Count`, `Plural`, `FirstLine`, `RoughDuration`, `ExactDuration`) in place of about 30 copies in `web`, `manager`, `node` and `setup`; the template functions call it, and photos' template function `durationText` is now `roughDuration`; `size`, `sizeText` and `gbText` are `units.Bytes` (2026-10-22). Every page, activity line, audit line, email and user error the whole suite produces was the same before and after. One change by design: a first letter outside ASCII (an Owner called "émilie") is now capitalised, where the byte-wise copies wrote a broken character
  - [ ] Wave 4, from D2: the lengths of time that fit neither of `words`' styles without new wording: monitoring's `durationText` (rounds down, counts days), the update check's `minutes` ("40 seconds"), maintenance's `roundHours`, the history page's Go `Duration.String` ("1m30s"), the idle choice's `idleText` and the S3 check's `days`; counts without thousands separators (`folderCounts`, a server's built-ins), which `words.Count` would give; and `manager` and `node` take an error's first line after trimming it, `web` and `setup` before
- [x] Wave 3: the structural changes the Owner chose (§11), merged by 2026-10-23
  - [x] D9: each provider's credentials check is the records code's own (`recordsAPI`: the TXT record set, then deleted), keeping Cloudflare's hint; Namecheap keeps its read-only check. `dns.FQDN` in place of `dnsrecords.fqdnOf`, a typed "not found", Roostack Cloud's provider in the list, a `conn` for one zone at a provider in place of `(hc, v, zone)`. `dnstest` has the one zone (the check's search for it is tested), logs every request, and refuses a CNAME beside another record; `dnsrecords`' own Gandi fake and `dns`' probe fakes are gone (2026-10-23). The check now sends what records do, so it differs from before: Porkbun and Spaceship replace a left-over test record rather than add one, Cloudflare's carries "Managed by Roostack", TTLs are 300 (Cloudflare's was 120, Route 53's 60), Gandi's TXT value is quoted, and Route 53's is XML-escaped
  - [ ] A second backup drive with the same label as one Roostack already knows (e.g. a new drive erased as ROOSTACK while the first is unplugged) gets the same mount point: `mountForGood` (`internal/agent/drives.go`) only checks that `/mnt/roostack-<label>` is empty, not that another fstab line uses it, so the new drive's line clashes and mounting it fails ("A dependency job for mnt-roostack\x2droostack.mount failed"). Found on VM 4 while checking S13 (2026-10-23); on `main` before wave 3
  - [x] S12: `serve` wires the controller a step at a time, each a method of a `controller` struct (`wireSetupPages`, `wireManager`, `wireWizard`, `wireWeb`, `wireCloud`, `wirePublic`, `wireNetwork`, `wireBackups`, `serveLabAPI`, `wireCatalog`, `startJobs`, `wireSetup`, `startCloud`, `wireNotifier`, `wireMonitoring`, `wireDNS`, `listen`), in an order `run` shows and explains; restarting is a `restarter`; `startMaintenance` is `serverJobs` (`cmd/roostack/jobs.go`); the package-level `cloudBackupSource` is a `cloudBackupKeys` that `serve` passes down; `serviceViews` and `setupToken` are `web.ServiceViews` and `web.SetupToken`, and `pullImage` is `podman.Pull`, each with a test (2026-10-23)
  - [x] `podman.Pull` can lose podman's reason: it reads stdout and stderr separately, so when the error line arrives before the progress, the error is only "exit status 125". `TestPull` fails this way on every run in VM 4, and once in a while on a Mac. Found while checking S2 (2026-10-23); `internal/podman` is as S12 left it Fixed on 2026-10-23: podman's output and errors share one writer, so exec gives them one pipe and they arrive in order, and the reason is the last "Error:" line wherever it is; `TestPull` passes in VM 5
  - [x] S13: the agent's `Handler` is a route table of one line or so per call (`route`, `action`, `do`, `read`), with named request and answer types shared by the client (`internal/agent/wire.go`); names are checked there, so the API tests show a bad one never reaches the host; a host's refusal is a 400 and its own failure a 500; every call that changes something is logged; `LinuxHost`'s firewall, time zone, update, reboot and WireGuard methods are in their files; one line splitter for the update stream and the dpkg filter (2026-10-23). The agent's API tests now run on a Mac too
  - [x] S2 steps 2 and 4: `manager.PlanChecks` (the 3-2-1 checks, the main backup's hint and what a plan lacks), `ServerLocation`, `SetServerLocation` and `ServerPlace`, `NewServiceNames` and `InstallServer`; "Needs attention" and the notifier are `internal/attention` (`Lab.For`, `Notifier`), reading the lab through small interfaces that `web.Server.AttentionLab` fills, with the low-space thresholds, Cloud backup's space and the host-changes cache beside them; `words.When`, monitoring's sentences on `monitor.Status`, `manager.AppVersion` and `UpdateRecord.Shown` in place of web's copies (2026-10-23). Every attention item, email and page the web tests produce is the same as before; on VM 4, Home's Needs attention, the backup plan and a notifier email through a local SMTP catcher
  - [ ] S2's other background jobs in web, left where they are because none fits cleanly yet: the monitor's checks (`MonitorChecks`, `MonitorOn`) read the DNS records' status, which `serve` sets only after monitoring starts, and the Monitoring page owns the on/off setting; the history cull (`RunHistoryCull`) needs the History page's list of servers, and its days are a setting monitoring reads too
  - [x] X6's static sites (round 1, 2026-10-23): the public help's headers add the website's `Permissions-Policy` and `Cross-Origin-Opener-Policy`, and its password gate has the website's test (`help/worker/gate.test.js`, `make gate-test`, in CI's test job). The two header builders stay apart (Python here, Node in Cloud's `site/tools/headers.mjs`), each saying to keep them alike
  - [x] D12: one kept-copy system, `internal/kept`: a copy is the folders set aside for one service at one moment, with why (`kept.Why`, its label in the Owner's wording); each server lists, puts back and deletes its copies (`node.Mover.KeptCopies`, `PutBackKept`, `RemoveKept`, `GET /v1/kept-copies`), and the restore page and the Servers page show one "Kept copies" list with the same labels and buttons, as in the approved mock-ups (`docs/mockups/kept-copies`). A restore from another server now keeps what was there as `before-restore`, and a put back after a restore in place as `before-put-back` (2026-10-23)
  - [ ] Remove the kept-copy routes from before 2026-10-23 (`/v1/kept`, `/v1/kept/put-back`, `/v1/kept/remove`, `GET /v1/restores/{service}/kept`, `POST /v1/restores/{service}/kept/remove`), the controller's fallback to them (`node/keptwire.go`) and `WireStatus.Kept`'s check, once no server in a lab can be from before then (the release after the first one has them)
  - [x] D11: a move (directly or through a backup), a restore and a gone server's restore are one procedure, `manager.transferJob` (`transfer.go`), in place of the 8- and 9-parameter functions; each keeps its own ending when the databases don't load (P3). One step now matches across them: a move through a backup clears what an earlier attempt left in the staging folders first, as a restore did (2026-10-23)
  - [x] T2, T8 and T9, Roostack's tests: `backup`'s restic tests run in parallel, each on a copy of one repository made once (`restictest.Init`, since `restic init` takes about 3 s), and so do `manager`'s and `labrestore`'s slow tests; the timings tests shortened by changing package variables are fields that each test sets on its own value (`Manager.waits`, `JobDeps.ReachTimeout`, `Repo.JunkRecheck`, `Local.buildPoll`), and the reconciler's settle is 100 ms in its test. `restictest.Bin` finds restic (and fails, rather than skips, when `ROOSTACK_RESTIC_BIN` won't run), `storetest.Open` opens a test's store, `b2test` is the one fake Backblaze, `nodetest.Base` the base of other packages' fake servers, and the hand-written wait loops use `testwait.For`. On a Mac under load, `go test ./...` went from 256 s to 109 s (`backup` 224 s to 61 s, `manager` 246 s to 65 s), and the full suite in VM 6 from 9 min 33 s to 4 min 32 s (2026-10-23)
- [x] Wave 4 (the maintainer, 2026-10-22): wording across both repositories, merged by 2026-10-23. The sample (now in `docs/WRITING.md`), then 4a (templates), 4b (Go-built text, logs, errors, the CLI), 4c (help), 4d (editor and `pkgspec`), 4e (Cloud's website, console and emails), 4f (Cloud's site and status page) and 4g (the project documents in both repositories); each batch's before-and-after list is in the shared notes (`w4a-changes.md` to `w4g-changes.md`)
  - [x] Out-of-date facts 4g found (fixed after it, 2026-10-23, in SPEC, ASSUMPTIONS, IMMICH-IMPORT, MIGRATION-PLAN and Cloud's ARCHITECTURE, DESIGN and RUNBOOK-DEPLOY; photoimport's unused dry run removed too): SPEC §6.9 says a whole-lab restore "comes with the installer" (it's on the first-run page); MIGRATION-PLAN's header says "Decided, not built" (SPEC §8.4 records it built on 2026-10-21); IMMICH-IMPORT §10 and §13 still list the dry run, dropped while building; ASSUMPTIONS M4 and D2 contradict what's built; Cloud's RUNBOOK-DEPLOY says nothing has run on the server (it has, on test, 2026-10-17); three plans in Cloud's DESIGN have since happened (the DNS move to Cloudflare; passkeys, twice)
  - [ ] Documents 4g didn't cover: TASKS.md, ARM64-PLAN.md, SECURITY.md, the READMEs in subfolders, and Cloud's `docs/BACKUP-STORAGE.md`
  - [x] S8 step 2: `startApplyLocked(reason)` in place of the `applyReason` field; one runtime copy of `lab.yaml` (`Manager.labNow`, swapped by `saveLab` after `UpdateLab` saves) in place of `public`, `noStops` and `statusPage`; `hiddenCache`, `switching`, `rollbackChecks` and `remoteConfigMu` are fields, not package-level; one `checkSecret` for install and retry; the server-naming helpers in `servers.go`; `Manager`'s fields grouped by feature (2026-10-23). Every activity line, user error, audit line, attention item, email and page the suite produces is the same as before
  - [x] S8 step 4, photos: `manager.Photos` (`Manager.Photos()`), reaching the rest of the controller through a small interface (`core`, `core.go`: the lab, the log, `node`, `nameOf`, `installedService`, `Apply`, and for photos the settings and media libraries); the emails when a migration starts and ends moved from web with it (`MigrationStarted`, `MigrationEnded`) and now have a test. All 166 emails a temporary test made in every case were the same before and after (2026-10-23)
  - [x] S8 step 4, storage for other labs: `manager.Guests` (`Manager.Guests()`, `guests.go`, `guesthost.go`) through the same `core`; this lab's storage at other labs is a backup destination, so it stays on `Manager`, in `remotestorage.go`. In web, `StorageSharing` is `Server.Guests`, and `StorageAtOtherLabs` stays in `ServiceManager`; `attention.Lab` has `Guests` (2026-10-23)
  - [x] S8 step 4, recovery key changes: `manager.KeyChanges` (`Manager.KeyChanges()`, `keychange.go`) through the same `core`, with the activity logs, maintenance jobs, Roostack Cloud backup and `keyRepos`, which stays on `Manager` in `backups.go` because restores use it too. In web, `RecoveryKeys` is `Server.Keys`. `Manager` now has 140 exported methods, from 168 before step 4 (2026-10-23)
  - [x] S11: `node.Local`'s photo migration and imports are types of their own, `localPhotos` and `localImports` (`Local.Photos()` and `Imports()` return them, no longer the Local), as `Remote`'s capabilities are; each is a view of the Local, whose `pho` and `imp` keep what they share while it runs. `Local` has 138 methods, from 210 (2026-10-23)

## Load review of the repeating jobs (2026-10-24)

What every repeating job in Roostack, Cloud, and the registry asks of shared services, reviewed with the maintainer; the fixes they chose:

- [x] The watcher's hourly commit would have started Publish every hour once `WATCH_TOKEN` is set (a new index each hour, every lab nudged): Publish skips pushes that change only `watch/` or `boms/`, and the watcher commits its state only when more than the time of the run changed, or once a day (registry branch `watch-workflow`, not pushed)
- [x] Every server's nightly work started in the same minute: the backup, the weekly maintenance, and the restart window now start at the server's own minute in the half hour after (`maintenance.Offset`, SPEC §6.9 "Each server at its own minute"); Settings → Updates shows the exact time
- [x] The registry's key statement was downloaded every hour: it's asked for with `If-None-Match`, as the index is
- [x] Cloud's name suffix was asked for every few seconds while Cloud was out of reach and a page was open: not again for a minute after a failure
- [x] In Cloud (branch `red-button`): edges' config pulls rewrite only the rows that changed; Cloudflare is asked only about the names a small change touches, and its Retry-After is honoured; so is Cert Spotter's
- [x] Roostack Cloud backup's 12-hour keys could run out during a long upload, and a 403 then counted as a failure that needs someone: keys are renewed once they're an hour old, and a command that fails once its keys have run out runs again at once with new ones (SPEC §6.9, docs/ASSUMPTIONS.md N10)
- [ ] Left: the watcher's feeds have no conditional requests (CISA's list is over 1 MB an hour), which needs somewhere to keep their ETags; logging in to Docker Hub in the registry's workflows if they meet its anonymous limit; the edges' config could carry a version so that an unchanged pull costs nothing

## roost.ac names policy (SPEC §6.11, "Roostack Cloud's names and relay"; built 2026-10-30)

- [x] The registry's `roost_ac` flag, the lab's report to Cloud (`PUT /v1/lab/public`), services Cloud doesn't allow kept private, and the pages (mock-up approved 2026-10-30). Cloud's side is on its own branch.
- [ ] The registry repository: document `roost_ac` in its README and `registry.yaml` docs, and flag Zipline when its package lands.
- [ ] Public ports (not web routes) of a refused service aren't limited: only names and the relay are. Look again if a flagged package ever has a public port.
- [ ] Cloud's outside checker recognising upload hosts and comparing what answers with the package a lab declared (the review's item 9).

## To discuss with the user

- [x] **Single sign-on when installing** (found 2026-11-06): it had been designed but never built. The Owner chose a tick on the install form, on by default (SPEC §5.2, as built 2026-11-06; `TestInstallWithSSO` in web and manager)
- [x] **Why Roostack Cloud isn't offered for backups** (found 2026-11-06): it was left out without a word unless the lab was linked and its account had backup storage. Now always listed, greyed out with why when it can't be chosen (not linked, no backup storage, or Roostack Cloud not answering: `Manager.CloudBackupOff`), with a link to Settings → Roostack Cloud for the Owner (the Owner's choice, 2026-11-06; `TestBackupPlan`)
- [x] **The lab's VPN** (the Owner, 2026-11-06; SPEC §6.12, "Reaching private services from away"): private stays the local network only; a WireGuard VPN becomes a standard part of a lab, with its own status and settings, devices added by QR code or file, and access to other home devices through it; with clear instructions for reaching private services remotely, especially on a cloud server. Built 2026-11-11 (SPEC §10.11)

## A real lab's notes (the maintainer, 2026-11-06)

From using `labtest.example.com`. Fixed on Roostack's branch `claude/lab-notes-1106` and the registry's `claude/private-admin-paths` (not pushed); the rest proposed in [docs/mockups/lab-notes/](docs/mockups/lab-notes/README.md) and agreed by the maintainer (2026-11-06: every recommendation, with item 5's confirmation as a modal), then built on the same branch.

- [x] **No memory or CPU on Home:** neither had ever been shown, and CPU wasn't read. Home has Memory and CPU figures, Servers a meter of each per server (`node.Usage`, `GET /v1/usage`; docs/DESIGN.md "Memory and CPU on Home"; ASSUMPTIONS L22)
- [x] **Seafile's admin public:** `private_paths` for Seafile (`/sys` and its admin APIs), Gokapi (`/users`, `/logs`) and Plik (its admin API), read from each app's source; new `-roostack.3` revisions on the registry's branch `claude/private-admin-paths`. ProjectSend's admin area is the app itself; AliasVault's `/admin` was already private. Not yet checked on a lab
- [x] **After installing, the service's page** rather than Home (SPEC §6.3.3, "Where installing leads")
- [x] **The sign-in page's logo:** up to six times as wide and 80 px high, sized from its file so it scales down without gaps (SPEC §5.2)
- [x] **Turning a service off for a while:** Turn it off / Turn it on, its address showing a "turned off" page, and `roostack service off|on` (SPEC §6.3.5)
- [x] **Data left by removed services:** Services → Removed, data kept, with Install again and Delete (a modal), and Delete its data too when removing (SPEC §8.1, "Data left by removed services")
- [x] **Storage clean-up:** each server's Clean up page, and old versions of services deleted every night a week after nothing uses them (SPEC §6.7, "Cleaning up")
- [x] **Single sign-on's own Settings page**, with a card on People (SPEC §5.2, "Single sign-on's own page")
- [x] **Name and look:** the lab's name, logo and colours on one page, used by the sign-in page, the status page, Roostack's sidebar, its tab icon, and its default theme (SPEC §5.2, "The lab's name and look")
- [ ] The registry's whole-index check fails on HedgeDoc 1.12.1-roostack.2: quay.io answers 404 for its pinned image again (found 2026-11-06, as with 1.12.0 on 2026-10-23)

## The big red button (SPEC §6.16, decided 2026-10-22)

Waited for the code-quality review to finish (the maintainer, 2026-10-22); the maintainer started the build on 2026-10-23. Everything is decided, `built_with:`'s shape included (docs/RED-BUTTON-PLAN.md §4.1).

- [ ] Phase 1, the button (built 2026-10-23, SPEC §6.16 "As built"): `public.pause` and `public_pause`; Caddy's page for outside visitors (first in the route block), the error page, public ports home-only, the sign-in page following its services, Paused on the status page; `built_with:` in pkgspec, the editor and the format reference; Home's **Pause public access…** page, the service page, Settings → Public access, lifting; roles, audit, Security emails, the weekly summary; `roostack public pause | resume | status`. Checked on VM7 (docs/ASSUMPTIONS.md P13). The status page and the emails checked too (P15). Left: a check through the lab's own edge and Roostack Cloud's relay, which needs a second VM as a cloud server and a development Cloud
  - [ ] Require `built_with:` in the package policy once the registry's packages have it (installs refuse a registry package with any policy problem, so not before): once the `built-with` branch is merged and published
  - [x] Pages show `built_with:` names as written (`php`): they show the registry's titles (PHP) from its list in the index (2026-10-23)
  - [x] A pause waited behind the rest of an apply, and a failed apply didn't reload Caddy: pauses now reach Caddy at once, a failed apply still reloads it, and the changes waiting are listed (SPEC §6.16 "Pausing doesn't wait", 2026-10-23)
  - [x] `roostack public` restarted Roostack to apply a change, which stopped a running backup: it now sends SIGHUP, and Roostack reads `lab.yaml`'s pauses again (2026-10-23)
  - [ ] `words.And` has no Oxford comma ("a, b and c"), which the writing rules now ask for (2026-10-23); it's shared, so for wave 4
- [ ] Phase 1, in the registry: `built_with:` for every package, and the list of names (title, a line, and the purls and CPEs the watcher will map from) in the index. Written on the branch `built-with` in the maintainer's checkout (2026-10-23, not pushed): new revisions of all 23 packages and `built-with.yaml`, passing `roostack registry index -check`. The names were checked against Syft's bills of materials for every newest image (2026-10-23): what's left is the maintainer's call (FFmpeg in Mealie and Paperless-ngx, Git in Radicale)
- [x] Phase 2, advisories (built 2026-10-23, SPEC §6.16 "As built, phase 2"): `advisories/` in the registry and the index's field, with the build's checks; matching on the controller; the automation setting; worked out each time and lifting by themselves; **Keep it public anyway**; updating at once; hourly fetching; emails. Checked on VM7 (docs/ASSUMPTIONS.md P16)
  - [x] A line in the lab's report to Cloud: how many public services are paused and since when (2026-10-23; Cloud's repository shows it)
  - [x] `roostack public status` lists advisory pauses (2026-10-23)
  - [ ] The registry repository: an `advisories/` folder, its CI running the build's checks, and a short guide for writing one
- [ ] Phase 3: Cloud's nudge; pausing at the relay's edges from Cloud's website (Cloud's repository); the "closed" level (firewall, edge, relay) for problems in Caddy or Roostack
  - [x] The lab's side of the nudge (`Relay.Registry`, `GET /v1/lab/news`) and of pausing at the relay's edges (`Relay.Paused`, shown, emailed, and lifted with `RelayRequest.Resume`), tested against the fake Cloud (2026-10-23, SPEC §6.16)
  - [x] Cloud's side of both, and showing the report's `paused` line on the lab's page (Cloud's repository: built on its branch `red-button`, 2026-10-24, not pushed; checked with VM7, docs/ASSUMPTIONS.md P19)
  - [x] The closed level (2026-10-23, SPEC §6.16 "As built, the closed level"): every server's firewall, the relay asked with `RelayRequest.Pause`, advisories naming Roostack releases asking on Home and lifting by themselves, `/pause/close`, `roostack public pause|resume -closed`. Checked on VM7 (docs/ASSUMPTIONS.md P18)
  - [x] Cloud's side of `RelayRequest.Pause`: close the edges for the lab's names while its requests say so (Cloud's branch `red-button`, 2026-10-24, P19)
- [ ] Phase 4, the watcher (docs/RED-BUTTON-PLAN.md §10.1; can start alongside phase 2; first part built 2026-10-23, SPEC §6.16, docs/REGISTRY-WATCH.md): `roostack registry watch` in the registry's CI reading OSV, GitHub's advisories, both KEV lists, EPSS, oss-security, projects' notices and new CrowdSec patch rules; matching on `built_with:`; draft advisory pull requests, a weekly digest, ntfy notifications for critical exploited matches; Syft bills of materials for exact matches, and its findings compared with `built_with:` in the registry's pull-request checks; then an AI first pass once the watcher works without it. Publishing with nobody around: not now, revisit after a few months of accurate drafts
  - [x] `roostack registry watch`: GitHub's advisories (packages' sources and Roostack's parts), CISA's list, CrowdSec's rules, EPSS, OSV for bills of materials; drafts, the digest, the state; a dry run with the real feeds (2026-10-23)
  - [ ] The workflow in roostack/services: written on the branch `watch-workflow` in the maintainer's checkout (2026-10-23, not pushed); then the variables, the `NTFY_URL` and `WATCH_TOKEN` secrets, `main` accepting the state's commit, and a Roostack release with `registry watch`
  - [x] Syft in the registry's CI and the comparison with `built_with:` (2026-10-23): `roostack registry images` and `bom-check`; the registry's scripts, the Bills of materials workflow, and Publish's pull-request step, on the local branch `boms` (on top of `built-with`), not pushed
  - [x] The registry's HedgeDoc couldn't be pulled: quay.io deleted the image its package pinned when the 1.12.0 tag was rebuilt for Node.js 24.22.1 (21 October). HedgeDoc 1.12.0-roostack.3 pins the tag's image now (checked: HedgeDoc 1.12.0 inside, pulled and run on a VM), on the local branch `hedgedoc-image` (2026-10-23, not pushed); `built-with` and `boms` are stacked on it, so HedgeDoc's built_with revision is .4
  - [x] A version whose image has gone upstream failed the registry's whole build: now, on an older version, it's a warning, and the version is marked `image_gone` and never offered (2026-10-23, SPEC §8.3.3); the newest's still fails, so HedgeDoc's fix (`hedgedoc-image`) is still needed
  - [ ] More sources: VulnCheck's list (needs an account), oss-security (check its feed is official), Codeberg's advisories for Forgejo, projects' own feeds
  - [ ] Later: the AI first pass, once the watcher works without it

## Your account and the lab's VPN (SPEC §5.3, §10.11; decided 2026-11-10 and 11)

- [x] The sign-in page and single sign-on's issuer at `my.<domain>`, `login.` no longer reserved (2026-11-11)
- [x] Your account: Services, Account, Security (where you're signed in), and Notifications, at `my.` and at `/account`; Members sent there from Roostack's pages; Appearance at `/appearance` (2026-11-11, SPEC §5.3 "As built")
- [x] The domain itself: the Owner's choice on Your lab's address (leave it alone, Your account, a service, another address, or a simple page), and a roost.ac lab's pages moving to `roost.<name>` (SPEC §5.3; built 2026-11-11)
- [x] The lab's VPN (SPEC §10.11), with Your account's VPN devices tab and Settings → VPN, devices connecting to the controller (2026-11-11, SPEC §10.11 "As built")
- [x] The agent's share of the VPN reviewed by a second session, and what it found fixed: link-local and private addresses for Everything, forwarding beside Docker, the pass-on rule, VLAN interfaces, and the smaller points (2026-11-14; SPEC §10.11)
- [x] What a VPN device reaches as two tick boxes, the home network and the internet, either or both, instead of one choice of three (2026-11-15)

## From the review of the agent, single sign-on, the lab API and config generation (2026-11-15)

- [x] Erasing a disk names what's on it; RAID, cache and cluster members aren't offered
- [x] Removing an fstab block leaves a line that isn't its own
- [x] A walled service's hand-off only works in the browser it started in
- [x] A link to signing out asks first
- [x] Reading a library "as its owner" only on drives Roostack mounted for media
- [x] A join with an existing server's ID is refused, until the Owner removes that server
- [x] Check that refusal on two VMs: the message the joining server shows, and joining after removing the old entry (2026-11-16; the message now names the server)
- [x] `max_body_size` checked in package files (a whole number of KB, MB, GB, or TB), and Caddy's route check refusing every kind of space and control character
- [x] Walled services' and Glances' loopback ports are open to local accounts on the server: left as it is (the maintainer, 2026-11-15)
- [x] Reviewed: what a server can send back to the controller, storage for other labs (`labnet/guests.go`), the edge's config (2026-11-15)
- [x] Check the VPN through another server on two VMs with the fixes of 2026-11-14 (2026-11-16: passes)
- [x] A guest lab's store hashes only of bcrypt cost 10 to 12; the controller keeps servers' readings at its own time and only for the services it placed (2026-11-16)
- [x] Caddy checks a new configuration before Roostack replaces its files (2026-11-16)
- [x] Erasing a disk with something on it: a USB drive unplugged and plugged back in, any other disk with `roostack drive erase` as root (2026-11-16, the maintainer's choice)
- [x] A server that joins has the lab's firewall at once, SSH open until its Remote access is chosen (2026-11-16, the maintainer's choice)
- [x] The VPN turns off whatever its server has become (2026-11-16)
- [ ] Containers can reach the server's SSH port whatever the firewall says, since they connect from the server itself (docs/ASSUMPTIONS.md; a login is still needed): not taken up for now
- [x] The VPN through another server: devices connecting to a cloud server in the lab, which passes their traffic to the controller over Roostack's network keeping their addresses; SSH to every server; the choice on Settings → VPN; Give it new settings (2026-11-12)
- [ ] The VPN through Roostack Cloud's relay (a question for Cloud's design)
- [x] Check Your account through Caddy on a VM with an address (done in use on the maintainer's lab, 2026-11-16): `my.` with no service using single sign-on, Roostack's pages signing in there, a Member sent there, and where you're signed in after a sign-in on a phone

## How each server is doing (SPEC §6.15.1; decided 2026-11-12)

- [x] The core: each server's processors, memory, swap, network, temperatures, and each service's share every minute, kept like the checks, with charts on Monitoring and alerts as problems (2026-11-12)
- [x] Glances for a live view: its official image, pinned and updated with Roostack, turned on for a server by an Owner or Admin, at its own address behind the sign-in page for Owners and Admins (2026-11-14)
- [x] Check Glances on a node on a VM: listening only on its address on Roostack's network, its firewall letting only the controller in, served by the controller's Caddy behind the sign-in page, and all of it gone when turned off (2026-11-15)
- [ ] Each server's traffic, in and out and between servers (the maintainer, 2026-11-24, with the relay passing each name to the server that serves it): counted on each server's own interfaces (its uplink, Roostack's network, `roostack-relay`), so it covers traffic that never touches Roostack Cloud, shown with the server's other readings

## Single sign-on: what's next (SPEC §5.2)

- [x] A service's own pages (public access, removing it) keep it marked in the sidebar, and the Services pages built without `pageData` (those two, the catalog, installing, adding a package of your own) list the services there at all (2026-11-06, `TestServiceSubpagesMarkTheService`); the service page's header no longer touches what's below it, and the catalog's "Add your own" card has its space above

- [x] On the first real lab (Linode, 2026-11-06) no app reached the sign-in page: the services' containers had started before DHCP gave the server its IPv4 address, so their network had none (ASSUMPTIONS C11). `roostack-wait-online.service` now holds `network-online.target` until the server has a route; and the card says what's happening while single sign-on is turned on or off, and when it's done or the app keeps stopping (SPEC §5.2, "While it's being set up")
- [x] Signing in from the sign-in page: `sso.oidc.start_path`, where an app starts signing in through the lab, linked from the sign-in page's list and the Open links (the maintainer, 2026-11-06; SPEC §5.2)
- [x] The status page's card says while it's being turned on or off, and when it's live (2026-11-06, SPEC §6.15 "While it's being turned on")
- [ ] Notice a rootless network without the server's IPv4 address (it came after the containers started, or changed later): compare `podman unshare --rootless-netns ip -4 addr` with the server's own, say so under "Needs attention", and offer to restart the services, which starts the network again (ASSUMPTIONS C11)

- [ ] Run the conformance suite again before each release that changes `internal/sso` or the sign-in page (docs/SSO-CONFORMANCE.md)
- [ ] Add the `sso` part to the registry's Mealie and Stirling-PDF packages (as in `internal/testdata/packages`), once a Roostack release has it (`requires.roostack`)
- [ ] The registry's single sign-on revisions say `requires.roostack: "0.1"`, which is right only if Roostack's single sign-on branches are merged before v0.1.0 is tagged (the first release, docs/RELEASING.md; development builds run any package). If 0.1.0 is tagged without them, raise each to the first release that has them
- [ ] If a network's options change after release: the reconciler removes and recreates a network whose `.network` file changed (stopping its service's containers first), since Podman keeps an existing network as it is (ASSUMPTIONS C8; SPEC §6.4)
- [ ] Later (the Owner, 2026-10-21): Uptime Kuma (its sign-in can be turned off only over its live connection with its password), PhotoPrism (free edition: people who sign in are guests, its admin isn't linked), Lychee (named providers only, none at our addresses), Ghost (a custom SSO adapter)
- [ ] Packages with env only: Vaultwarden, Miniflux, Linkwarden, PhotoPrism, Actual Budget, HedgeDoc; check each app's first admin is the installing Owner (Miniflux and Actual need it)
- [ ] Services on another server: the controller makes the client secret and sends it in the assignment; `AddHost` to the controller over WireGuard; Caddy lets the lab's servers reach the sign-in page
- [ ] Removing a service: delete its `service_access` rows (`internal/web/services.go`, left alone while the package editor changes it)
- [ ] Check on a lab with a real address: a real certificate, the sign-in page public (CrowdSec, AppSec, the login limit, its DNS record), and a backup and restore keeping the signing key (docs/ASSUMPTIONS.md V6)
- [ ] Later (SPEC §5.2): single sign-out (back-channel logout), signing-key rotation, choosing an app's admins per service

- K5: setup-code approach for first-run setup (add to SPEC?)
- roost.ac must go on the Public Suffix List before people get subdomains there (so browsers keep one lab's cookies away from another's); the request takes weeks, so file it early (SPEC §6.6)

## Memory (SPEC §6.1, "Memory"; built 2026-11-21)

- [x] **How much the services leave:** 200 MB and a tenth of the server's memory, between 300 and 600 MB (the maintainer, 2026-11-21). `generate.MemoryKept`
- [ ] **Roostack, Caddy, and CrowdSec use less memory,** so that 400 MB kept is enough on a 2 GB server, where Roostack's protection was still broken through now and then (SPEC §6.1, "Memory", "Tried on a 2 GB VM"). On the Linode (0.1.10, 2026-11-21) Roostack held 182 MB of its own, CrowdSec 52 MB, and Caddy's group 50 MB. Profiled on a 2 GB VM with six services (2026-11-21):
  - [x] Every page parsed all the shared templates: 58 MB, now 13 MB (each page gets the parts it calls). A fresh Roostack holds 32 MB rather than 88 MB.
  - [x] The checks every minute parsed every service's package again; the lab's copies are now kept parsed (`state.packageCache`), handed out as deep copies.
  - [ ] Each password check holds 64 MiB: the maintainer kept 64 MiB, with a few checks at once (`authkit.SetMaxChecks`, on the security review's branch, not merged yet).
  - [ ] Caddy's own Go heap is 5 MB (so `GOMEMLIMIT` wouldn't help); most of its group is Podman's pasta, 29 MB, and on the Linode pasta and rootlessport came to about 65 MB. Whether Caddy could use the host's network instead: later (the maintainer, 2026-11-21).
  - [ ] Measure on the Linode once released.
- [ ] Measure on the Linode once released: Home's first view after a quiet spell, Roostack's swap, and `memory.events` (`low` on `roostack.service`, `high` on `roostack-services.slice`)
- [ ] Later, if needed (docs/archive/MEMORY-PLAN.md E, G): systemd-oomd on the services' slice; disk weights

## Email through Roostack Cloud, and services' email (SPEC §6.13; proposed 2026-11-23)

- [x] Settings → Email offers Roostack Cloud (linked labs) or your own mail server; Roostack's own email through Cloud, to the lab's confirmed people (2026-11-29, SPEC §6.13 "As built"; Cloud's side: its DESIGN §8, branch `lab-mail`)
  - [x] The lab reports its people's addresses to Cloud, and the page shows who has confirmed
  - [ ] End to end on test, once Cloud's side is deployed with `labs_from` (Cloud's TASKS)
  - [x] Each person turns the lab's email through Cloud on and off on their own Notifications tab, in place of the Owner's Ask again (2026-11-29, SPEC §6.13; Cloud's side on its branch `self-switch`)
- [x] A local mail server for services, each with its own login, passing mail to Cloud or the Owner's server; refused on the lab, with the reason on the service's page, for someone who isn't a confirmed person when through Cloud (2026-11-29, SPEC §6.13 "Services' email"; go-smtp, on the controller, `mail:` in packages)
  - [x] Cloud's side: a service's HTML and name (merged 2026-11-29, on test with migration 65)
  - [x] Checked on a VM with real services and the Owner's own SMTP server (docs/ASSUMPTIONS.md V30, V31)
  - [ ] Through Cloud on test, with a lab linked to a test account
  - [x] Services get the mail settings only once the lab can send email, restarted with them when an Owner sets it up (2026-11-30, the maintainer's choice: apps such as Vaultwarden turn things on only with them)
  - [ ] `mail:` in the registry's packages, a few at a time: Forgejo, Gitea, BookStack, Paperless-ngx, and Mealie published (2026-11-29), Vaultwarden (0.1.13) and Ghost (0.1.14, `.Mail.Address`) on 2026-11-30; next, the Node apps (Outline, Docmost, Linkwarden, Papra, Affine), which likely need `.Mail.Address` too
  - [ ] Maybe: a cap per service on the Owner's own server, so a runaway service can't get the account suspended

## Keeping services away from Roostack's own user (docs/CONTAINER-ISOLATION-PLAN.md)

- [x] A block of IDs for each service (Option A) prototyped on two VMs: it worked, but each service would keep its own copy of every image it uses, and the change would reach most of Roostack. Deferred by the maintainer (2026-11-21); SPEC §6.10 item 7 says what an escaped container would be
- [ ] Go through the hardening list (Option 0) together: `NoNewPrivileges` for every container, fewer capabilities, read-only root filesystems per package, whether a needed kernel restart is visible, and whether a container can reach Roostack's listeners on the host

## Roostack's own DNS server (SPEC §6.5.3; decided 2026-11-22)

Phase 1, before direct serving's phase 2 (built 2026-11-22; each step tested before the next):

- [x] `internal/labdns` on `golang.org/x/net/dns/dnsmessage` (agreed 2026-11-22): the lab's names answered (`A` with the serving server's home address, `AAAA` and `HTTPS` empty), everything else passed on as it came, NXDOMAIN for `use-application-dns.net`, UDP and TCP on 5055, recursion refused outside the home network and the VPN range, check names noted for a minute and distinct home addresses counted for 7 days, a Unix socket for the daemon; unit tests and a fuzz test on the parsing
- [x] `roostack dns` and `roostack-dns.service` in the Debian package, sandboxed tighter than the daemon (the names file and its socket only), started only on the server chosen to run it
- [x] The names file (`/var/lib/roostack/dns/names.json`) from the list Caddy's sites come from, with the old address's names; the upstreams from `/run/systemd/resolve/resolv.conf` (else `/etc/resolv.conf`) without the server's own addresses, the probe for a router sending questions back, Quad9 or the Owner's address otherwise
- [x] `config.ResolverRoostack`, automatic meaning Roostack's own when no DNS service is installed; `resolverOf` for it; the server running it (the controller at home, else a home node the Owner chooses); Servers that use it too can't tick that server
- [x] On a node: the names with its assignment, its own firewall rules, the lab API for the check and the count
- [x] Firewall: 53 → 5055, UDP and TCP, for `trust.Home` and every VPN device (`agent.People`), IPv4 and the server's `fc00::/7` addresses
- [x] Settings → Where it is and DNS: Roostack's own first, its addresses, server, upstream, devices this week, and Details (names, file, log); Settings → VPN: devices whose files are from before the change
- [x] The check on Your account → Services: a hidden picture from `check-<token>.<domain>` (the CSP's `img-src` for that host), `dnscheck.js` asking for the answer, a link that does the same without scripts
- [x] Help: what it does, the router steps (LAN/DHCP, not WAN; a public second server; IPv6; a reserved address), when the router can't
- [x] Checked on a VM with a network namespace as a home device and one as a VPN device: answers, passing on, refused from outside, the loop guard, the check in the browser (desktop and phone width)

Later:

- [ ] With direct serving's phase 1: the Needs attention note (a cloud node's public route with parts kept private, no home device on the lab's DNS for 7 days), and the controller's Caddy keeping a site for each route a cloud node serves directly
- [x] With direct serving's phase 2: per-name answers with a home node's address, and per-name lines in Pi-hole's and AdGuard Home's templates (2026-12-21, with the controller in the cloud: SPEC §10.5 "At home with the controller in the cloud")
- [x] Publish `pihole` 2026.11.0-roostack.2 and `adguard-home` 1.0.2-roostack.2 (branch `claude/home-names` in roostack-services) once Roostack 0.2.0 is released: done 2026-12-22
- [x] The same home-names change in `adguard-home` 1.0.3 (1.0.3-roostack.1 was published without it) and `pihole` 2026.12.0: published as 1.0.3-roostack.2 and 2026.12.0-roostack.1, 2026-12-22
