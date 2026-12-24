# Handing the controller to another server (plan, 2026-11-30)

**Built** (2026-11-30 to 2026-12-13): SPEC.md §10.1 is the record of what was built.

The design as it was put to the maintainer: a planned hand-over first, then promotion from a node's replica on the same machinery.

**Decided (2026-11-30), the maintainer:** 1A (the job moves), 2A (`100.96.0.1` moves with it), 3A (an epoch from the lab's certificate authority), and 5B (between home and the internet from the start). Decisions 4 and 6 as proposed below (the maintainer, 2026-11-30). **Decided (2026-12-01):** the lab's DNS server and VPN stay on the old controller (home devices and the router know them by its address; Settings can move them later), and a router's port forward for public services is named and confirmed before the switch. **Changed (2026-12-01), the maintainer: decision 2 is now "each server keeps its own address".** Backup repositories on a server's disk are reached at that server's address (`rest:http://100.96.0.2:8000/…`, in the controller's database and each server's lab.yaml), which the swap would have broken. So `100.96.0.1` is a second address on whichever server runs the lab (beside its own, which its store keeps using), and only the lab's first controller, whose own address was `100.96.0.1`, takes a free one; backups at its store follow it there. Its own-disk backups (a local folder only the controller could reach) become a store on it, with the same files; a drive or another folder stops the hand-over until the Owner chooses another place. Replicas come with promotion, but the state copy is built once for both ("What I'd build first", step 2).

## Why

Today the controller is fixed: the server a lab was set up on runs it for good. There are three cases where that hurts:

1. **New hardware.** The most common one: a one-server lab whose NUC is old or full. Today the only way is a backup, then a restore onto the new machine, with the lab down in between and every service's data coming back from the backup.
2. **The controller in the wrong place.** A lab started on a cloud server that now has a NUC at home (or the other way round), and wants the UI, Caddy, and the lab's DNS there.
3. **The controller is gone** (a dead disk, a cancelled VPS). Today it's the same restore from backup onto a new machine, and the other servers wait until it's back. This is promotion, the second part.

## What the controller holds

Everything here has to reach the new controller, or be made again there.

| What | Where | In a hand-over |
|---|---|---|
| The database (people, sessions, servers, backups' records, the single sign-on signing key, Cloud's token) | `roostack.db` | Copied, with Roostack's pages frozen meanwhile |
| The lab's settings, services, packages, own packages | `lab.yaml`, `services/`, `packages/`, `local-packages/` | Copied |
| The lab's certificate authority | `labca/` | Copied (every server's certificate stays valid) |
| The recovery key, backup credentials | the state folder | Copied |
| The link to Roostack Cloud | `cloud/` | Copied (the lab keeps its identity) |
| The catalog | `catalog/` | Fetched again |
| Caddy's certificates | Caddy's data | Copied, so that Let's Encrypt isn't asked again for every name |
| Roostack's network's hub (`100.96.0.1`, every server's WireGuard peer) | the agent's `roostack` interface | Moves: see decision 2 |
| The lab's VPN (`link.<domain>:51822`), if the controller serves it | the agent's VPN interface | Moves with its key, so devices keep their files |
| The ways in: Caddy for every public name, the edge's and the relay's tunnels, DNS records | generated | Generated again on the new controller, and pointed there |
| What runs only there: the UI, the manager, monitoring, the mail server, the lab's DNS server (at home), pruning | — | Started on the new controller |

Two things are outside Roostack's reach and need a person:

- **A router's port forward** (when the lab's way in is port forwarding at home): it points at the old controller's address on the home network, and the Owner has to change it on the router. The page will say so, with the new address, before anything moves.
- **Devices that use the lab's DNS server** by its address: the same, if it moves to another address on the home network.

## Decisions

### 1. What moves: the controller's job, or the whole computer

- **A. The job moves between servers already in the lab (chosen).** The controller becomes a role that any server can take: the new controller keeps its own ID and services, and the old one stays in the lab as a node with its services, until the Owner removes it. New hardware (case 1) is then the existing pieces, in order, on one guided page: join the new computer, move each service to it (moving already works), hand over, then remove the old one. Promotion (case 3) is the same job moving to a node that's already there.
- **B. The new computer becomes the old one.** The controller's whole identity (its ID, keys, network address and services' data) is copied onto a fresh server, which then is the controller, and the old one is wiped. It's what restoring the controller from a backup already does, done live. It's simpler for case 1 alone, but it doesn't help case 2 or promotion, because a server already in the lab has an identity of its own.

### 2. Roostack's network: what happens to `100.96.0.1`

The controller is the hub every server connects through, at `100.96.0.1`. That address is written in 27 places: firewall rules that trust the controller, the mail server's address for services on other servers, and Caddy's routes to other servers.

- **A. The address belongs to the job (chosen 2026-11-30; changed 2026-12-01: see the top).** Whoever is the controller is `100.96.0.1`. The old controller takes a new address for a node, and the new one gives up its node address. Nothing else in the lab changes address, so services on other servers keep reaching the mail server, and the firewall rules stay as they are. The new controller keeps its own WireGuard key: every server is told the new hub's key and where to reach it, before the switch.
- **B. Servers learn the controller's address.** A variable everywhere the constant is now. It's more general, but the change would touch every one of those places, for no gain the Owner would see.

### 3. How servers know who the controller is

Each server trusts one controller by its ID, written at joining (`membership.json`), and refuses lab API calls from anyone else. Two ways for that to change:

- **A. An epoch, signed by the lab's certificate authority (chosen).** Each controller's certificate carries the role and a number, the **epoch**, that goes up by one at every hand-over. A server follows a controller whose certificate says controller with an epoch higher than the one it knows, and it never goes back to a lower one. A planned hand-over needs nothing more: the current controller tells each server, and the new controller's certificate proves it. Promotion then works the same way: the promoted node opens the lab's certificate authority from its replica with the recovery key, and gives itself a controller certificate with the next epoch. The servers already trust that authority, so there's no new key to share, and an old controller that comes back sees the higher epoch and stands down.
- **B. Only the current controller's word.** The old controller tells each server the new controller's ID. It works for a planned hand-over, but not for promotion, where the old controller can't speak.

### 4. While it happens

A hand-over in two steps, so that a failure leaves the lab as it was:

1. **Getting ready.** The old controller checks what will block the switch, or need a person: the new server reached by every other server, enough space, the same release of Roostack on both, and the port forward or DNS changes. Then the pages say what will happen and ask the Owner to confirm, with a second factor.
2. **Copying.** Roostack's pages freeze (a page saying "Roostack is moving to *server-2*", which will refresh by itself), and the old controller copies its state to the new one over the lab API. Services keep running on every server meanwhile, and public visitors keep coming in through the old controller's Caddy.
3. **The switch.** The new controller starts the controller's part, and each server is told to follow it (the new hub, the new epoch). Once every server reachable has followed, the old controller stops its controller's part and becomes a node. The ways in move over: DNS records, the edge's and the relay's tunnels, and Caddy, with public services unreachable for a moment.
4. **If it doesn't finish.** Until the switch, the old controller still has everything and takes over again by itself if the new one doesn't answer within a few minutes, and the page and the log say why. A server that was unreachable during the switch will follow when it's next reached, since the new controller's epoch is higher.

Roostack's pages are away for as long as the copy takes (seconds for most labs, the database and settings being small), and public services for the switch itself.

### 5. Home and the internet

A lab is either at home or on the internet (`network` in `lab.yaml`): it decides whether Roostack's pages are public, what "the home network" means, and how public services come in. Moving the controller from home to a cloud server changes that.

- **A. The same kind of place only, at first.** Home to home, or cloud to cloud, and the page says why another server can't take over yet. Most of case 1 is home to home.
- **B. Either way (chosen).** The hand-over also changes the lab's kind of place, with the questions the setup wizard asks (public pages or tunnels only, the way in). **Built (2026-12-05), the maintainer's choices:** onto the internet, the lab's edge and Roostack Cloud's relay are turned off; home, the way in defaults to the router's port forward, with the lab's own edge or the relay offered (SPEC.md §10.1).

### 6. Who can do it

The Owner only, with a second factor, as for other changes that touch the whole lab. The whole page will be shown to Admins, but they won't be able to start it.

## Promotion, afterwards

**Decided (2026-12-06), the maintainer:** the Owner takes over from a page on the server itself (`https://<its address>:8443`), shown only while it can't reach its controller, or with a command over SSH; the recovery key opens the replica, and on the page an Owner's username, password, and code are checked against the people in it (the command asks only for the key since 2026-12-24); the other servers look for the new controller (each keeps a list of the others' addresses and, after 10 minutes without hearing from its controller, follows one that proves it's the controller for a higher epoch); replicas go out at most hourly when the lab's state has changed. **Built (2026-12-06 and 07): the replicas, taking over (the command and the page), the other servers looking for the new controller, and the old one standing down when it can reach its backups** (SPEC.md §10.1). An old controller that can't reach them won't notice: an accepted limit (the maintainer, 2026-12-07).

Once the hand-over works, promotion needs three more things:

- **Replicas.** Each server keeps a copy of the controller's state (the database and the settings, the lab's certificate authority among them), encrypted with the recovery key, sent with its assignment when it changes, and at most daily (SPEC.md §10.1 already says so). A server can't open its copy without the recovery key, which is kept only on the controller.
- **Promoting.** On any server's own page, "*controller* is gone: run the lab from here" asks for the recovery key, then opens the replica and starts the controller's part with the next epoch (decision 3). The page says what the replica misses: changes since its date.
- **The old controller coming back.** It sees the higher epoch from any server it reaches and stands down: it stops its controller's part and offers to join the lab again as a node. Two controllers must never both run the lab, and the epoch is what stops that, as the SPEC asks. Telling a dead controller from a network split is the Owner's call, made when they choose to promote.

## What I'd build first

1. The epoch and the role in certificates, with servers following a higher epoch, and `100.96.0.1` moving with the job, tested on two VMs with no UI: a command that hands over on the old controller. **Built (2026-11-30), without the command and the VM test** (SPEC.md §10.1 says what): the state folder and the database mix the lab's data with each server's own (an empty `host` means the controller; a node keeps its own settings in its own database), so the new controller can't start until step 2 copies the state properly. The command and the VM test come with step 2.
2. The state copy, the frozen pages, and taking over again if it doesn't finish. The copy is one bundle of the controller's state, made to serve replicas too: a hand-over sends a fresh one over the lab API; a replica will be the same bundle, encrypted with the recovery key, sent from time to time. A hand-over doesn't use replicas, because a replica can be up to a day old and the old controller is there to send the latest. **Built (2026-11-30), with the command and the VM test** (SPEC.md §10.1, docs/ASSUMPTIONS.md CH1). Two changes from this plan: the next controller installs the lab's state while it's still a node, before the switch, so that a bundle that doesn't install stops the hand-over with nothing changed; and the old controller doesn't yet take the job back by itself if the new one doesn't answer (it keeps the lab's state and says so), because the other servers may have followed already and would have to be brought back too: that's for after step 3, with the pages.
3. The ways in moving (DNS records, the edge, the relay, and the VPN), and the pages: getting ready, the switch, and the log.
4. Crossing between home and the internet: the setup wizard's questions on the getting-ready page, and the lab's kind of place changing at the switch.
5. "Replace this server": the guided page for new hardware.
6. Promotion: replicas first, then the page.

Each step is tested on VMs before the next, as for multiple servers at first (SPEC.md §10.9).
