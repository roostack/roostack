# When things go wrong

If a computer has died or is about to, start with
[My server is old, or has died](../servers/old-or-dead.md).

## Needs attention

When something needs you, the home page says so under **Needs attention**,
with a link to where it's fixed. When there's nothing, it says
**Everything's working**. Red items are problems, amber ones are worth a
look soon, and the rest are for information.

The ones you're most likely to see:

Backups aren't set up
:   Until they are, a failed disk means losing everything. Set up
    [your backup plan](../backups/index.md).

The last backup had a problem / No backup has finished in the last two days
:   The message says why. Often a backup drive that isn't plugged in, or a
    full disk. **View backups** shows the details; fix the cause, then
    **Back up now**.

    If it names a service, only that service's backup failed or is missing
    some files, and the others were backed up. Roostack won't update that
    service by itself until a backup of it works.

Backups are only stored on …
:   Your plan has no copy away from home. Add one: see
    [Where backups can go](../backups/places.md).

The last change didn't finish
:   Something went wrong applying a change, such as a service that
    couldn't be downloaded. The message says what went wrong, and
    **View services** shows which service it was.

*Service* didn't finish setting up
:   A setup step failed. The service's page shows what went wrong, with
    **Try again**. See [Add a service](../services/add.md#finishing-setup).

Devices at home can't find your services yet
:   See [Reaching your services from home](../settings/domain.md#reaching-your-services-from-home).

Your lab has no address yet
:   Its services are running but can't be reached on the web until it has
    one: see [Your lab's address](../settings/domain.md).

Anyone who can reach *server* can try to log in to it over SSH until you choose who may
:   A server that joined your lab has the lab's firewall from the start,
    but keeps SSH open until you choose, so nobody is locked out. Choose,
    and Roostack will apply it at once: see
    [First-run setup](../start/first-run.md#4-who-can-log-in-to-this-server).

Roostack removed files it can't read from *server*'s backups
:   Something added junk to those backups, which stopped them working. See
    [Files removed from backups](backup-junk.md).

Some of *server*'s backups have dates that don't make sense
:   See [Backups with odd dates](#backups-with-odd-dates).

Changes Roostack didn't make
:   See [Updates and restarts](../settings/updates.md#changes-roostack-didnt-make).

## Backups with odd dates

Roostack chooses which old backups to remove by their dates, so a wrong date
could cost you a good backup. Before removing any, it looks for backups dated
in the future, and for ones that weren't there the last time it looked
although their date is more than a day before that. Where it finds some, it
will keep every old backup of the same service there until you decide.

- **The server's clock was wrong for a while,** or you put backups there
  yourself, such as with `restic copy` or by
  [bringing back hidden ones](../backups/taken-over.md): choose **These dates
  are fine**, and old backups will be removed as usual again.
- **Neither is true:** the server may have been taken over. Check what runs
  there and who can sign in to it, and if in doubt, reinstall it and add it to
  your lab again. Leave the dates as they are meanwhile.

New backups will continue either way.

## A service shows a chicken instead of itself

When a service can't answer, its address shows a picture and a short
explanation instead. What they mean:

Asleep on the job (502)
:   The service isn't answering: it's stopped, or still starting after a
    restart. Check it on its page in Roostack (the link is on the page when
    you're at home); **Restart** often helps.

Still hatching (503)
:   It's starting up. The page will try again by itself.

Taking its sweet time (504)
:   It took too long to answer, often because it's busy with something big.
    Try again in a moment.

Too many chickens (403, 429)
:   Your address sent too many requests, or failed to sign in too often, so
    it's blocked or slowed down for a while. If it wasn't you, wait and try
    again.

Nobody roosts here (404)
:   No service uses this address. Check the link, or the service's address
    on its page in Roostack.

At home, the page also has **Details**: the error itself, for working out
what went wrong. Visitors from outside see only the picture and the words.

## Other problems

- [Locked out](locked-out.md): a forgotten password or a lost phone.
- [Restore a whole lab](restore-lab.md): your lab's only server died or was
  lost.
- [Files removed from backups](backup-junk.md): junk a server added.
- A service's data is broken: [Get something back](../backups/restore.md).

### Nothing opens

If Roostack's page and your services don't load at all, and you don't see a
[chicken](#a-service-shows-a-chicken-instead-of-itself):

1. Check that the server is switched on, its network cable is in, and your
   router is up.
2. At home, check that your device is on the same network as the server,
   such as your home Wi-Fi rather than mobile data.
3. If only the names don't open, see [Reaching your services from
   home](../settings/domain.md#reaching-your-services-from-home).

### It works at home but not away

A private service only opens at home or over your [lab's
VPN](../settings/vpn.md). For a service you've [made
public](../services/public.md), see [If it doesn't
work](../services/public.md#if-it-doesnt-work).

### The server that runs your lab is gone

If your lab has other servers, you can [run the lab from one of
them](../servers/gone.md#when-the-server-that-runs-the-lab-is-gone). Try that
before restoring the whole lab from its backups.

??? note "For technical users"

    Start with the logs:

    ```bash
    journalctl -u roostack -u roostack-agent --since today
    ```

    A service's containers, and their units:

    ```bash
    sudo -u roostack XDG_RUNTIME_DIR=/run/user/$(id -u roostack) systemctl --user status 'roostack-<service>-*'
    sudo journalctl _UID=$(id -u roostack) -t roostack-<service>-<container>
    ```

    `roostack apply -dry-run` shows whether the server matches its
    settings. See [Where files live](../reference/files.md) and
    [Command line](../reference/cli.md).
