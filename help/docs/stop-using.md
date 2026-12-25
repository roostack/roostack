# Stop using Roostack

You can take your files and databases with you and remove Roostack. Removing
it will **stop your services** but won't delete your data, and if you
install Roostack again, everything will start again.

These steps are for one server, in a terminal on it (or over SSH). In a lab
with several servers, do them on each.

## Before you start

- Make any [public services](services/public.md) private again, and remove
  the port forwarding you added on your router.
- If you set your router or your devices to use this server for DNS, change
  that back, or they'll stop finding websites.
- If your lab is linked to [Roostack Cloud](settings/cloud.md), unlink it.
- Keep your [recovery key](start/recovery-key.md) if you want your backups
  later: [restic](https://restic.net) will open them with it, without
  Roostack.

## 1. Save your databases

Do this first, while the services are still running. A dump is one file per
database that another installation can load.

Where backups are set up, choose **Back up now** on the **Backups** page and
wait for it to finish. The dumps will be in
`/srv/roostack/services/<service>/db-dump/`, and step 3 will copy them with
the rest of the service's files.

Without backups, make each dump yourself. First list the containers: the
databases are the ones named `roostack-<service>-db-<name>`.

```bash
cd /
sudo -u roostack XDG_RUNTIME_DIR=/run/user/$(id -u roostack) podman ps --format '{{.Names}}'
```

Then, for a PostgreSQL database:

```bash
sudo -u roostack XDG_RUNTIME_DIR=/run/user/$(id -u roostack) podman exec roostack-<service>-db-<name> \
  sh -c 'pg_dump --format=custom -U "$POSTGRES_USER" "$POSTGRES_DB"' > ~/<service>.dump
```

For MariaDB (for MySQL, write `mysqldump` and `MYSQL_` instead of
`mariadb-dump` and `MARIADB_`):

```bash
sudo -u roostack XDG_RUNTIME_DIR=/run/user/$(id -u roostack) podman exec roostack-<service>-db-<name> \
  sh -c 'MYSQL_PWD="$(cat /run/secrets/db-password)" mariadb-dump --single-transaction --no-tablespaces --routines --triggers --events -h 127.0.0.1 -u "$MARIADB_USER" --databases "$MARIADB_DATABASE"' > ~/<service>.sql
```

PostgreSQL dumps are in PostgreSQL's custom format, so load them with
`pg_restore`, including the ones in `db-dump` whose names end in `.sql`.
MariaDB and MySQL dumps are ordinary SQL, and a `.sqlite3` file in `db-dump`
is a copy of an SQLite database.

**Home Assistant in a virtual machine** needs no dump. In Home Assistant,
make a backup under **Settings → System → Backups** and download it with its
encryption key: a new Home Assistant will offer to restore it when you first
open it.

## 2. Remove Roostack

```bash
sudo apt purge roostack
```

This will stop your services, which can take a few minutes, and keep them
from starting with the computer. It will then list what's left.

??? note "`apt remove` or `apt purge`"

    Both will stop Roostack and your services and delete Roostack's
    programs. Neither will delete your data.

    `apt remove` will also leave Roostack's settings for apt:
    `/etc/apt/apt.conf.d/52roostack-unattended-upgrades` and
    `/etc/apt/sources.list.d/roostack.sources`, which it will turn off.
    `apt purge` will delete both files and the few systemd settings Roostack
    added.

??? note "If a service doesn't stop"

    The services run under the `roostack` user's own systemd manager, which
    has three minutes to stop. If the terminal says that some are still
    running, this will end them at once:

    ```bash
    sudo systemctl kill --signal=SIGKILL "user@$(id -u roostack).service"
    ```

`apt autoremove` will then remove what was installed only for Roostack,
Podman and restic included.

## 3. Copy your files

| Folder | What's in it |
|---|---|
| `/srv/roostack/services/<service>/` | The service's files, its database, and its dumps |
| `/srv/roostack/media/<service>/` | Its large files, such as photos and videos |

Media libraries you added from another drive or a NAS are still where they
were. Folders you [moved to another disk](reference/files.md) in `lab.yaml`
are there instead.

Many files belong to the users inside the containers, so copy them as root,
then make the copy yours:

```bash
sudo cp -a /srv/roostack/services/<service> /path/to/copy
sudo chown -R "$USER:" /path/to/copy
```

## What's left on the computer

**The firewall** will be gone after the next restart. If the computer can be
reached from the internet, set up another one first.

These stay until you delete them:

| What | Where |
|---|---|
| Your data, settings, and the recovery key | `/srv/roostack` and `/var/lib/roostack` |
| Backups kept on this computer or its drives | `/srv/roostack/backups`, `/mnt/roostack-<drive>/` |
| The `roostack` user, which owns them | |
| SSH with keys only, if you chose it | `/etc/ssh/sshd_config.d/10-roostack.conf` |
| The lab's network (WireGuard) | `/etc/wireguard/roostack*.conf` |
| The lab's DNS for this server's own lookups, if you chose it | `/etc/systemd/resolved.conf.d/roostack.conf` |
| Ports 80 and 443 open to programs without root | `/etc/sysctl.d/60-roostack.conf` |
| Drives and shares mounted at start | `/etc/fstab`, each line under a `# Added by Roostack` comment |
| The firewall's rules and other files of Roostack's helper | `/etc/roostack` |
| The swap file, if the installer made one | `/swapfile`, and its line in `/etc/fstab` |

??? note "Undoing them"

    To stop the lab's network and keep it from starting again:

    ```bash
    sudo sh -c 'for f in /etc/wireguard/roostack*.conf; do [ -e "$f" ] && systemctl disable --now "wg-quick@$(basename "$f" .conf)"; done'
    ```

    To allow SSH passwords again, and to use your network's DNS again:

    ```bash
    sudo rm -f /etc/ssh/sshd_config.d/10-roostack.conf && sudo systemctl reload ssh
    sudo rm -f /etc/systemd/resolved.conf.d/roostack.conf && sudo systemctl restart systemd-resolved
    ```

    To delete the data too, first remove Roostack's lines from `/etc/fstab`
    and restart, so that no drive or share is still mounted
    (`findmnt | grep roostack` should show nothing). Then delete
    `/srv/roostack` and `/var/lib/roostack`. This can't be undone.
