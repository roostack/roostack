# Replace a server with a new computer

When a server is old, slow, or about to fail, the Owner can swap it for a
new computer. Roostack will move everything on it to the new one, step by
step: its services, the lab controller's job if it has it, the lab's DNS
server and VPN, and its backups, which the new computer will keep adding
to. You'll then take the old server out of the lab.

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
      later. A service that can't move, such as one reading a media
      library that isn't on the new computer yet, can only be removed;
    - the old server's media libraries (below);
    - other servers' backups kept on the old server's disk, and the old
      server's own there (below);
    - other labs' backups kept on the old server (below);
    - when the old server runs the lab, the same questions as
      [Make another server the lab controller](controller.md);
    - where the new computer will keep adding to the old server's backups
      (below). A drive plugged into the old server can't be used from
      there: tick that you'll move it, and once everything has moved
      Roostack will offer it as the new computer's main backup;
    - when the old server is the lab's way in for public services (a cloud
      server that visitors come in through), how visitors will reach
      public services once the old server is out of the lab (below);
    - what you'll need to change on your router.
4. Enter your password and a code from your authenticator app, and choose
   **Start moving**.

You can leave the page: the move will continue, after a restart too, and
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
will keep adding to the old server's backups at each of its places that the
new one can use too, such as Roostack Cloud or a storage provider. Each
service then keeps all its backups in one place, from before and after
the move, and nothing is stored twice. The old server will stop backing
up and lose its access there, and the new computer will make its first
backup straight away.

Services that have moved won't be backed up again until then, so it's
best to let the replacement run straight through.

## Backups other servers keep on it

When other servers back up to the old server's disk, Roostack will copy
their backups to the new computer, so those servers will keep backing up
there, with all their history. It will copy them first, before any service moves, while
those servers continue backing up as usual. Then, one server at a time,
it will wait until that server isn't backing up, copy what's arrived
since, check every file, and switch the server to the new computer, so no
server will miss a night's backup.

For a server whose backups you'd rather not copy, choose **Don't copy
them**. Its backups will stay on the old server's disk, where the lab
can't reach them once the old server is out. If they were its main
backup, choose a new place on its Backups page: Roostack will remind you
under Needs attention.

The old server's own backups on its disk aren't copied unless you tick
**Copy … own backups too**. Then the new computer will keep adding to
them on its own disk. Backups on the same computer won't help if that computer
fails, so a backup away from it, such as online storage or a friend's lab,
matters more.

## Other labs' backups on it

When the old server keeps backups for other labs (**Settings → Storage for
others**), Roostack will copy them to the new computer and tell each lab's
Roostack where to find them. Those labs will keep backing up as usual while
the copy runs, and their backups stay encrypted with their own keys, so
neither computer can read them.

Before you start:

- **Tell their owners.** Start stays off until you tick that you've told
  the owners of the labs whose backups you're copying.
- **Choose where they'll reach the new computer.** If it's a cloud server
  with an address of its own, Roostack will suggest that. If it's at home,
  forward UDP port 51821 on your router to the new computer once
  everything has moved: Roostack will remind you.
- **A lab you'd rather not copy:** choose **Don't copy them** and tick that
  you understand it will lose its backups here when the old server leaves.
  Roostack will tell that lab at once that it can't store backups here any
  more, so that it can choose another place.

Each lab will see a notice that its backups are moving, and its owner
will get an email. Once they've moved, its Roostack will switch to the new
computer by itself, usually within minutes. A lab running an older
Roostack may not switch by itself: the plan marks it, and the last page
says which labs have switched, so you can ask its owner to update Roostack
before you take the old server out. Until then, the old server will keep
telling labs where their backups went.

## Media libraries

A service that reads a media library will find it on the new computer once
there's a library with the same name there. The plan lists each of the old
server's libraries, where it is, and which services read it. Do what each
one needs before you start, since libraries can't be added while the
replacement runs:

- **A folder on the old server's own disk:** Roostack will copy it to the
  same folder on the new computer first, before any service moves. The copy
  will belong to Roostack there, and files Roostack can't read won't be
  copied. For a lot of data, or to keep who owns each file, choose **I'll
  put it on … myself**: copy it yourself (the plan shows an `rsync`
  command), then add the library on the new computer with the same name.
- **A drive:** unplug it from the old server and plug it into the new
  computer. Once Roostack finds it there, choose **Add … on …** and it
  will add the library with the same name and settings.
- **A network share:** choose **Add … on …**, which opens the form with the
  share's details filled in, and enter its password, which only the old
  server has.

A library that no service reads won't hold the move up. Roostack will
forget it when you take the old server out, and its files will stay where
they are.

## Public services

When the old server is the cloud server that visitors to public services
come in through (**Settings → Public access**), the way in will move once
everything else has moved. If the new computer has an address of its own
on the internet, it will take over. Otherwise the plan will ask you to
choose another cloud server in the lab or port forwarding at home.

When Roostack manages your DNS records, it will point your public addresses
at the new way in by itself. When it doesn't, the plan and the last page will say where to
point them at your DNS provider.

## If a step fails

The move will stop there and say why. A service that didn't finish moving
will be running on the old server again. Choose **Try again** to continue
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

The backups the old server made are part of the new computer's now, so
you can still restore a service from them, apart from those on its own
disk that you didn't copy: they stay on that disk.

??? info "Technical details"
    The plan is kept in the controller's database (the setting `replace`),
    so it continues after a restart, and after the hand-over on the new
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

    A library's copy is read as Roostack's own user on the old server, at
    the library's mount point, so it holds just what the services reading
    it see, and written as that user on the new one. The new computer's
    agent only makes the empty folder for it, under `/mnt`, `/media` or
    `/srv`, and never takes over a folder that's there already.

    Backups kept on the old server are in its backup store
    (`/srv/roostack/backups`, served by restic's rest-server), one folder
    per server. They're copied file by file, as Roostack's own user, who
    owns both stores. Restic names every file but a repository's config
    after its contents' SHA-256 and never changes one, so the new computer
    checks each file against its name as it arrives, and a second pass
    copies only what's new. Lock files aren't copied, and the weekly
    removal of old backups waits while a replacement runs. Before a server
    is switched, the lab controller runs `restic check` on its copy; if
    that fails, the server stays on the old store. Switching gives the
    server a new password for the new store and the new address; its
    restic key stays the same, and its backup results move with it.

    Other labs' backups are in `/srv/roostack/backups/guests`, one folder
    per lab, and are copied the same way. Since each lab's own Roostack
    can delete its old backups there, the last pass happens with their
    storage paused on the old server and also deletes what they deleted.
    The new computer gets a key of its own for the link to other labs,
    so the old server, wherever it ends up, can't pretend to be this lab's
    storage. Each lab hears of the move in the answer to its hourly usage
    request, over the link it already has, then asks every couple of
    minutes, and switches its link once its backups are there, or once
    the old server has stopped answering for 10 minutes after saying
    where they're going.
