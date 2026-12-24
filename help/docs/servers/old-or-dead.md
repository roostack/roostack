# My server is old, or has died

Find what happened below, and follow the link for the steps. Whatever you
do, keep the old computer and its disks until everything works on the new
one.

## It still works

I want to swap it for a new computer
:   [Replace a server with a new computer](replace.md). Roostack will move
    everything to the new one, even if it's your only server. Do this while
    the old one still works: it's easier than restoring from backups.

I want to keep it, but give some of its work to another server
:   [Move a service](move.md), one at a time. If it runs your lab,
    [another server can do that instead](controller.md).

## It won't start, or I can't reach it

Check it first: is it switched on, is its network cable in, and is the
router on? If it's only been switched off or offline, it will reconnect by
itself, and nothing will be lost by waiting. If its disk still works in
another computer, or a repair is possible, that's worth trying too.

If it isn't coming back, what to do depends on your lab. The server that
**runs the lab** is the one that serves Roostack's pages: usually the first
one you set up.

It was my only server
:   [Restore a whole lab](../trouble/restore-lab.md) onto a new computer.
    You'll need your recovery key and backups that weren't on the dead
    server.

I have other servers, and Roostack's pages still open
:   [Restore its services](gone.md#restoring-its-services) onto another
    server.

I have other servers, but it was the one running the lab
:   [Run the lab from another server](gone.md#when-the-server-that-runs-the-lab-is-gone),
    then restore its services. You'll need your recovery key.

All my servers are gone
:   [Restore a whole lab](../trouble/restore-lab.md) from the backups of the
    one that ran the lab, then
    [restore the other servers' services](gone.md#restoring-its-services).

## I don't have what I need

My recovery key is lost
:   If the server that runs the lab still works, it can
    [show you the key again](../start/recovery-key.md). If it doesn't,
    the only copy left is on its disk, in `/var/lib/roostack/backup-key`:
    connect the disk to another computer that runs Linux, and read the file
    as root.

Nobody can sign in
:   [The recovery key alone is enough](gone.md#nobody-can-sign-in) to run
    the lab from another server. If the server that runs the lab still
    works, see [Locked out](../trouble/locked-out.md).

There are no backups, or they were on the dead server
:   If its disk still works, your files are on it, in `/srv/roostack`:
    connect it to another computer that runs Linux, and open them as root.
    [Where files live](../reference/files.md) says what's in each folder.
