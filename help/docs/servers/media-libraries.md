# Media libraries

Films, TV, music, books, and photos you already have can be played by
services like Plex, Jellyfin, and Navidrome without copying them. A **media
library** is a folder with a name: a folder on a USB drive or second disk,
a network share on a NAS, or a folder already on the server. Services can **read** a library but
never change it, and Roostack **doesn't back libraries up**: they're things
you have elsewhere, or keep safe yourself.

Each server has its own libraries. A service reads those of the server it
runs on.

## Adding a library

On **Settings → Media libraries**, choose **Add a library…** for the server
the files are on:

1. Under **Where is it?**, choose **Drive** (a USB drive or second disk) or
   **Folder on** the server (a folder under `/mnt`, `/media`, or `/srv`).
   For a drive, choose which one. Roostack will mount a drive
   **read-only**, so nothing on it will change.
2. A drive starts as the whole drive. To use one folder on it, or to choose a
   folder on the server, press **Choose a folder…**: open folders until
   you're in the one you want (each says how many folders and files it
   holds), then press **Use** with its name.
3. Give the library a **name**. It's also the library's folder's name inside
   services, in lower case (`Films` becomes `films`). Roostack will suggest
   the folder's name.
4. Tick the **services that can read it**, then **Add library**.

A drive that holds your backups can't be a library: keep media on another.

## A share on a NAS

Under **Where is it?** on the same page, choose **Network share**:

1. Choose the kind: **SMB** (Windows sharing, what most NASes offer) or
   **NFS**.
2. Type the NAS's name or address (`nas.local`, `192.168.1.20`) and the
   share's name as the NAS calls it. The whole share will become the
   library, so share just the folder you want.
3. For SMB, a **username and password** on the NAS, or leave them empty for
   a share anyone on your network can open. An account that can only read is
   best.
4. Give it a name, tick the services, then **Check and add the share**.

Roostack will first mount the share for a moment to check it and tell you
if the NAS refused the username and password, has no such share, or didn't answer; nothing
will be saved until it works. The password will be kept on that server
only, in a file only the system can read, and Roostack's pages will never
show it again.

If the NAS is switched off, services will see an error instead of their
files, and the list will say **Not answering**. Switch it back on and the
share will be mounted the next time a service looks.

## Files only their owner can read

On a drive formatted on Linux, some folders may be readable only by the
person who owns them. Roostack will look at the files and say how many
services couldn't open, and whose they are. You can then tick **Let services
read them as …**: Roostack will mount the folder so that person's files show
as its own, for that library only. Services can then read everything that
person can, and still change nothing. Nothing on the drive will change, and
removing the library will undo it. Files belonging to other people will stay
unreadable.

This is only offered for a folder on a drive, and only for an ordinary
user's files, never the system's. The drive must be one Roostack mounted
for media itself, such as a USB drive nothing else on the server uses. On
a disk the server already mounts (one you set up in `/etc/fstab`), other
things may be kept beside the media, so Roostack won't read anyone's
private files there: give services read access to the folder on the server
instead, for example with `sudo chmod -R o+rX /data/films`.

## Choosing what a service reads

A service that plays media will ask which libraries it can read when you
install it: all of them are ticked unless you untick some. Change it later
in the service's **Settings**, under **Media libraries**, or from a
library's page (**Manage** on the list).

Inside the service, each library is a folder of its name in the service's
media folder (for most, `/media`): add them there as the service's own
libraries, e.g. Plex's *Films* library from `/media/films`.

## Another service's folder

Some services make files that others play: Deluge's downloads, say, for
Jellyfin. Their folder is a library too, named after the service and the
folder (`deluge-downloads`), on the same server: tick it like any other
library, and the service reading it will see it read-only, while the
service it belongs to writes to it. It will stay a library for as long as
that service is installed, and it's backed up, or not, with that service.
Services on other servers can't read it yet.

## Unplugging a drive

Services will see an empty folder while a library's drive is unplugged, and
the list will say **Not connected**. Plug it back in and the next time a
service looks, the library will be there again: nothing will need
restarting.

## Removing a library

On the library's page, **Remove library**. Services will stop seeing it;
the files will stay where they are.

## Where things are

| What | Where |
|---|---|
| A library | `/mnt/roostack-library/<name>`, read-only |
| A drive used for libraries | `/mnt/roostack-media-<drive>`, read-only, in `/etc/fstab` by its UUID |
| What a service can read | `/mnt/roostack-library-views/<service>`, mounted into the service |
| A share's username and password (SMB) | `/etc/roostack/shares/<name>.cred`, readable by root only |
| A share | a line in `/etc/fstab` marked `# Added by Roostack: media library <name> (a share)` |
