# Replace a server with a new computer

When a server is old, slow, or about to fail, the Owner can swap it for a
new computer. Roostack will move everything on it to the new one, step by
step: its services, the lab controller's job if it has it, the lab's DNS
server and VPN, and its backups, which the new computer will carry on
with. You'll then take the old server out of the lab.

It works for any server, the one running the lab included, and for a lab
of only one server.

## How

1. On **Servers**, choose **Replace … with a new computer…** on the old
   server's card.
2. **Add the new computer.** Choose where it will reach this server (its
   home-network address when both are at home), then make a join code.
   Install Debian 13 and Roostack on the new computer, open its setup page,
   choose **Add it to a lab you already have**, and paste the code. The
   page will move on by itself once it has joined. A server that's already
   in the lab and runs no services can be chosen instead.
3. **Check the plan.** The page says:
    - whether the new computer has room, runs the same release, and can be
      reached;
    - what will move, smallest first, and how: copied directly, or through
      a backup for a large service. You can choose **Remove it** for a
      service instead, which keeps its backups so you can restore it
      later. A service that can't move, such as one reading media
      libraries on the old server, can only be removed for now;
    - when the old server runs the lab, the same questions as
      [Make another server the lab controller](controller.md);
    - where the new computer will carry on with the old server's backups
      (below). A drive plugged into the old server can't be used from
      there: tick that you'll move it, and once everything has moved
      Roostack will offer it as the new computer's main backup;
    - when the old server is the lab's way in for public services (a cloud
      server that visitors come in through), where the way in will go
      (below);
    - what you'll need to change on your router.
4. Enter your password and a code from your authenticator app, and choose
   **Start moving**.

You can leave the page: the move will carry on, after a restart too, and
**Servers** shows how far it's got. Until it has finished, installs,
updates, and other changes to the lab will wait, and every page will say
so, so that nothing lands on the old server as it empties. That includes
tonight's automatic updates, which will run the next night instead. If a
step fails, changes will keep waiting until you choose **Try again** or
**Stop replacing**. While the lab controller's job moves,
Roostack's pages will pause for a minute, then open again served by the
new computer.

## Backups

Roostack will back the old server up before anything moves, so every
service has a recent backup. Once everything has moved, the new computer
will carry on in the old server's backups at each of its places that the
new one can use too, such as Roostack Cloud or a storage provider. Each
service then keeps all its backups in one place, from before and after
the move, and nothing is stored twice. The old server will stop backing
up and lose its access there, and the new computer will make its first
backup straight away.

Services that have moved won't be backed up again until then, so it's
best to let the replacement run straight through.

## Public services

When the old server is the cloud server that visitors to public services
come in through (**Settings → Public access**), the way in will move once
everything else has moved. If the new computer has an address of its own
on the internet, it will take over. Otherwise the plan will ask you to
choose another cloud server in the lab or port forwarding at home.

Public addresses will follow by themselves when Roostack manages your DNS
records. When it doesn't, the plan and the last page will say where to
point them at your DNS provider.

## If a step fails

The move will stop there and say why. A service that didn't finish moving
will be running on the old server again. Choose **Try again** to carry on
from that step, or **Stop replacing** to leave things as they are: nothing
that has moved will move back, so the lab will keep both servers, with some
services on each.

## Taking the old server out

Once everything has moved, the page says whether the new computer has made
a backup, and reminds you of any router change. Open a service or two to
check they work, then choose **Take … out of the lab**. It's the one step
that can't be undone: the old server will stop being part of the lab and
keep nothing of it. Its disk will still have what it had, so erase it
before you give it away or recycle it.

The backups the old server made are part of the new computer's now (apart
from those on its own disk), so you can still restore a service from them.

??? info "Technical details"
    The plan is kept in the controller's database (the setting `replace`),
    so it carries on after a restart, and after the hand-over on the new
    controller, which receives it with the lab's state. Each service moves
    as [Move to another server](move.md) does, and the hand-over is the
    same as `roostack controller hand-over`, except that the old server's
    backups on a drive or folder of its own don't stop it: the new
    controller forgets them, as the old server is leaving. Its log is on
    the moving page under Technical details.

    Every server backs up in a folder named after it at each place
    (`roostack/<lab>/<server>`). The new computer keeps the old server's
    folder rather than starting its own, with a key of its own in each
    repository and the old server's taken away. Since a server's folder
    then isn't named after it, the lab controller seals its backups with
    a key made from the recovery key (`backup-seal.json` in its state), so
    that a [full-lab restore](../backups/restore.md) can still tell its
    backups from one another server made.

    The way in for public services moves as choosing it in **Settings →
    Public access** does (the lab setting `public.edge`), after the DNS
    server and VPN.

    Not yet: moving media libraries, a backup store other servers use, or
    other labs' backups to the new computer. The plan's
    checks say when one of those stops it.
