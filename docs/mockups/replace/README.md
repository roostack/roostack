# Replace this server (mock-ups)

Step 5 of [the controller hand-over plan](../../CONTROLLER-HANDOVER-PLAN.md):
an Owner swaps one computer for a new one, and Roostack moves everything
across, step by step, then takes the old one out of the lab.

They use Roostack's real stylesheets from `internal/web/static`. Opened
straight from the file in a browser, they work. In a preview that can't
read the files next to them (such as an editor's), they lose their styles,
so serve the repository instead:

```sh
python3 -m http.server 8797 --bind 127.0.0.1
```

Open <http://127.0.0.1:8797/docs/mockups/replace/servers.html> and use the
bar at the bottom to go through the pages.

| Page | What it shows |
|---|---|
| `servers.html` | **Replace nuc with a new computer…** on each server's card |
| `add.html` | Step 1: install Roostack on the new computer and join it with a code |
| `plan.html` | Step 2: the checks, what will move and how, the new computer's backups, what the person will need to do, and the password and code |
| `libraries.html` | Step 2's media libraries (2026-12-06): a folder on the old server's disk to copy, a drive to move, a share added again, and one no service reads |
| `store.html` | Step 2's backups other servers keep on the old server (2026-12-06): copied, then each server switched; Don't copy; the old server's own, optional |
| `guests.html` | Step 2's other labs' backups (2026-12-06): copied and each lab told, Don't copy with a second tick, the Owner's tick that they've told them, and what a lab sees |
| `progress.html` | Step 3: moving one thing at a time |
| `done.html` | Step 4: what to check, then **Take nuc out of the lab** |

## Design

- **It's built from what exists.** Each service moves as **Move to another
  server** does (`manager.MoveService`: copied directly, or through a backup
  for a large one); the lab's job moves as **Make … the lab controller**
  does; the old server goes as **Remove** does. The new part is the plan
  that runs them in order, carries on after a restart, and says where it's
  got to.
- **The controller can be replaced too.** Removing a server can't remove
  the one running the lab, so for the controller the hand-over comes after
  its services have moved and before it's taken out; the new controller
  finishes the plan. The plan is a lab setting, so it travels in the
  hand-over's bundle.
- **You can leave and come back.** While it runs, Servers shows a notice
  with how far it's got, and the old server's card says **See how it's
  going**.
- **The rest of Roostack keeps working** while it runs, except installing,
  moving or removing services. Pages freeze only for the minute of the
  hand-over.
- **No rollback.** If a service's move fails, it starts again on the old
  server, as moving a service does, and the move stops there with **Try
  again** or **Stop replacing** (a lab of two servers, with some services
  on each). Until the old server is taken out it keeps a copy of each moved
  service's data (its Kept copies).

## Decided (2026-12-05)

1. **Name and place:** "Replace nuc with a new computer…" on every server's
   card, for an Owner, including the controller and a lab of one server.
2. **Order:** services one at a time, smallest first; then the lab's job;
   then the DNS server and the VPN.
3. **The DNS server and the VPN move with it,** with the router's steps.
4. **The new computer's backups** go to the same places as the old one's,
   each in a folder of its own, as every server's do. A drive plugged into
   the old server isn't replaced by the new one's own disk: the plan offers
   "I'll move the drive", and without it the new computer has no main
   backup until the Owner chooses one, which Needs attention says. The old
   server's backups stay, listed as "nuc's backups (before the move)", so
   any service can be restored from them; they're pruned as usual until
   the Owner forgets them.
   *Not* taking over the old server's backup folder: a full-lab restore
   checks that the server in a backup matches its folder (a guard against
   forged backups), uses each folder's latest backup, and the "removed"
   mark in a folder would stop the new server's backups.
   **Changed later the same day (the maintainer):** a folder of its own
   stored everything twice, which could be a deal breaker, so the new
   computer now carries on in the old server's folder: the old server is
   backed up first, and once everything has moved the new one takes its
   backups over and the old one stops. The controller seals its backups
   for the full-lab restore, the "removed" mark skips a folder another
   server carries on in (SPEC.md §6.9, "Carrying on in another server's
   folder").
5. **The first backup is a check, not a requirement:** a ✓ or ✗ on the
   last page, and the confirmation says so when there's none.
6. **Taking the old server out is the Owner's click,** after the checks.
   By then it runs no services; jobs it did for others (a backup store,
   the lab's edge, another lab's backups) have moved as steps of the plan.
7. **Each service is Move or Remove it** (keeping its backups). Remove is
   chosen where Roostack can tell it won't work on the new computer, such
   as a library on a share it can't reach. No "leave it on the old server".
8. **A server already in the lab** that runs no services can be chosen.
   Its own backups are kept (unless they're on its own disk), and the room
   check counts any Kept copies on it.

Known limit, not built: a full-lab restore of the old controller's backup
from before a hand-over brings back a lower epoch, which the other servers
won't follow; they can be joined again. It needs the new controller lost
before its first backup.

## Media libraries (decided 2026-12-06)

`libraries.html`. The maintainer's choices:

1. **A folder on the old server's own disk** is copied by Roostack, unless
   the Owner chooses to put it there themselves (the page gives an rsync
   command that keeps owners, and a link to add it). Roostack's copy
   belongs to Roostack on the new server: keeping each file's owner would
   need the agent to write files as root with any owner, a new power. The
   agent only makes the empty folder, as it does a backup folder.
2. **A drive:** once the new server finds it, **Add … on …** adds it there
   in one click with the same name and settings.
3. **When:** every library is copied first, before any service moves.


## Backups other servers keep on the old server (decided 2026-12-06)

`store.html`. The maintainer's choices:

1. **Copy, then switch each server:** everything is copied while the
   servers carry on backing up. Then, one server at a time, Roostack waits
   until it isn't backing up, copies what arrived since, checks, and
   switches it, so no server misses a night's backup. (Not chosen: pausing
   every server's backups for one copy.)
2. **The check:** the new server checks each file against its name (restic
   names files after their SHA-256) as it arrives, then the controller runs
   `restic check`. (Not chosen: `restic check` alone, or `--read-data`.)
3. **Don't copy them** is offered for each server: its backups stay on the
   old server's disk, and taking the old server out records a main backup
   as lost, as when any server is removed.
4. **The old server's own backups** there are copied only if the Owner
   ticks it: backing up to yourself is worth less, so it's the exception.

## Other labs' backups (decided 2026-12-06)

`guests.html`. The maintainer's choices:

1. **Copy them and tell the lab** by default. A lab mustn't have its
   backups moved without knowing (it gets a notice and an email), nor be
   left behind and lose them unnoticed: copying needs the Owner's tick that
   they've told the labs' owners, and **Don't copy them** a second tick
   that the lab will lose its backups when the old server leaves.
2. **A new key** for the new server's link to other labs, not the old
   server's: the old server, wherever it ends up, can't pretend to be this
   lab's storage, and no secret travels.
3. **Pause only for the last pass**, which also deletes what the labs'
   own Roostack pruned meanwhile.

Changed while building: a lab on an older Roostack can't take a new invite
for storage it already has, so instead of an invite, the plan and the last
page ask the Owner to have its owner update Roostack.
