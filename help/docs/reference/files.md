# Where files live

Everything Roostack generates is a plain text file you can read. This page
lists where each thing is. The folders under `/var/lib/roostack` and
`/srv/roostack` are the defaults; they can be changed in `lab.yaml`
(`paths:`).

!!! warning "Read, don't edit"

    Roostack writes most of these files from its own settings and
    overwrites changes made by hand. Change things through Roostack's pages
    (or the files marked *desired state*), and it will rewrite the rest.

## Settings and state: `/var/lib/roostack`

Owned by the `roostack` user, and readable only by it (and root).

| Path | What it is |
|---|---|
| `lab.yaml` | Lab settings: domain, DNS provider, paths, backups, restart window. *Desired state* |
| `services/<name>.yaml` | Each installed service: its package version, web address, ports, settings, and server. *Desired state* |
| `packages/<name>/<version>.yaml` | The [package](packages.md) file each installed service runs from, copied from the catalog when it was installed. A newer Roostack's catalog doesn't change it, and it's backed up with the lab, so a restore brings back exactly what ran. Copies no service uses are deleted. *Desired state* |
| `catalog/` | The services you can install, on the controller: for each, the [package](packages.md) file Roostack would install and the project's logo (`<name>/<version>.yaml`, `icon.png`), fetched from the [service registry](../settings/updates.md#services-you-can-install) with its signed list (`index.json`, `keys.json`, and their `.sig` files) and `status.json` (the last check). Not backed up: it's fetched again |
| `roostack.db` | Roostack's database (SQLite): people and their sessions, the audit log, the lab's servers, backup destinations (with online storage accounts' keys) and results |
| `node.json` | This server's ID and name |
| `backup-key` | On the controller, the [recovery key](../start/recovery-key.md), which encrypts every backup (keep a copy elsewhere); on another server, its own key to its main backup. `backup-key.new`, `.old`, and `.change.json` while the key is being changed. Never backed up |
| `backup-copies/<name>.key` | On a server other than the controller, its key to each extra backup |
| `backup-key-hints.json` | Which key file in each backup a key opens (no keys in it) |
| `mail-password` | The password for sending email |
| `cloud/` | The link to [Roostack Cloud](../settings/cloud.md): the lab's key and certificate, `link.json`, and `requests.log` |
| `cloud-backup-keys.json`, `cloud-prune-keys.json` | Roostack Cloud's short-lived storage keys, while backups go there. Never backed up |
| `setup-token` | The first-run setup code; deleted once the Owner exists |
| `setup-tls.crt`, `setup-tls.key` | The [setup page](../start/install.md#check-the-setup-pages-certificate)'s self-signed certificate and its key, for the home network during first-run setup; deleted when setup is finished |
| `caddy/` | The generated web server config: `Caddyfile`, and `sites/<name>.caddy` for each service; the pages it serves as plain files: `status/` (the [public status page](../servers/monitoring.md)) and `domain/` (the [simple page](../settings/domain.md#the-address-on-its-own) at your address on its own) |
| `caddy-data/` | HTTPS certificates and the certificate account |
| `caddy-image.log` | The output of the latest download of Roostack's web proxy image (Caddy), shown on the Services page while it runs |
| `caddy-logs/` | The web server's access log, while anything is [public](../services/public.md), for CrowdSec |
| `crowdsec/` | CrowdSec's configuration and database, while anything is public |
| `labca/` | The lab's own certificate authority, on the controller: it vouches for each server on the lab's network |
| `labnet/` | This server's certificate for the lab's network, and `membership.json` (its role and address) |
| `wireguard-keys.json` | A copy of the lab network's WireGuard keys, for backups |
| `maintenance-journal.json` | The maintenance job running now, so an interrupted backup resumes after a restart |
| `parked/` | A file for each service that's stopped while its data is [moved](../servers/move.md) or [restored](../backups/restore.md), saying how far that is. Nothing starts the service while it's there. Deleted when it's done, and not backed up |
| `db-dump/` | The consistent copy of `roostack.db` taken before each backup |
| `home/` | The `roostack` user's home folder: containers, images, and generated units (below) |

### Generated units: `/var/lib/roostack/home/.config/containers/systemd`

One [Quadlet](https://docs.podman.io/en/latest/markdown/podman-systemd.unit.5.html)
file per container and network, all named `roostack-*`:

| File | What it is |
|---|---|
| `roostack-<service>.network` | The service's private network |
| `roostack-<service>-<container>.container` | Each of the service's containers |
| `roostack-<service>-db-<name>.container` | A database Roostack runs for the service |

systemd turns each file into a unit: `roostack-<service>-<container>.service`
for a container, and `roostack-<service>-network.service` for a network.
Roostack's own parts run the same way, such as `roostack-caddy` (the web
server) and `roostack-backup-store` (backups other servers keep here). See
their state with:

```bash
sudo -u roostack XDG_RUNTIME_DIR=/run/user/$(id -u roostack) systemctl --user status 'roostack-*'
```

## Your data: `/srv/roostack`

| Path | What it is |
|---|---|
| `services/<name>/<storage>/` | Each service's data. Some apps read their settings from a file in it, which Roostack writes from the service's settings: its [config files](packages.md#the-parts), shown on the service's page under **Technical**, each with its path |
| `services/<name>/db/<name>/` | A service's database files |
| `services/<name>/db-dump/` | Its database dump, made before each backup |
| `media/<name>/<storage>/` | Large data such as photos and videos (can be a separate disk) |
| `backups/` | Backups kept on this server's own disk, and other servers' and labs' backups it stores |

A folder named `<folder>.before-restore-<time>` is the data a restore
replaced, and one ending `.before-move-`, `.moved-to-<server>-`,
`.before-import-`, or `.before-put-back-` and a time is data a move,
bringing data in, or a put back set aside. Each is listed under **Kept
copies**, on the **Servers** page and the service's restore page, with why
it's there, until you delete it.

## Roostack itself

| Path | What it is |
|---|---|
| `/usr/bin/roostack`, `/usr/bin/roostack-agent` | The programs |
| `/usr/lib/systemd/system/roostack.service`, `roostack-agent.service` | Their systemd units |
| `/usr/lib/systemd/system/roostack-wait-online.service` | Holds the system's "network is online" at boot until the server has its address, so that the services' containers start with it |
| `/usr/share/roostack/caddy/Containerfile` | How Roostack's web server image is built, on each server |
| `/usr/share/roostack/mysql-initdb/roostack-schemas.sh` | Run once as root in each MySQL or MariaDB container when it first starts: it lets the app's user make the database's [more schemas](packages.md#the-parts) |
| `/etc/apt/sources.list.d/roostack.sources` | Where Roostack's own updates come from: its apt repository, and the series this server follows (`Suites:`). You may point `URIs:` at a mirror ([Updates](../settings/updates.md#roostacks-own-updates)) |
| `/usr/share/keyrings/roostack-archive-keyring.gpg` | The key Roostack's packages are signed with, which apt checks them against |
| `/etc/apt/apt.conf.d/52roostack-unattended-upgrades` | Nightly updates: Debian's stable updates and Roostack's fixes install by themselves, and only Roostack restarts the server |

## Changes to the host

`roostack-agent` is the only part of Roostack that runs as root. Besides
setting the time zone, installing OS updates, and restarting the server, it
changes only these:

| Path | What it is |
|---|---|
| `/etc/roostack/firewall.nft` | The firewall (nftables), loaded again at start |
| `/etc/roostack/tunnels.json` | The tunnels to the lab's other servers for public ports that keep visitors' addresses (`roostack-t<n>` interfaces, with their routing rules at preference 5200 and tables), made again at start |
| `/etc/roostack/ssh-unblocked.json` | When you unblocked each address that guessed too many SSH passwords, for a day, so it isn't blocked again for the same ones |
| `/etc/sysctl.d/60-roostack.conf` | Lets containers use ports 80 and 443 |
| `/etc/ssh/sshd_config.d/10-roostack.conf` | SSH with keys only: no passwords, no root logins, while **Remote access** says so |
| `/etc/wireguard/roostack*.conf` | The lab's network (`roostack`), other labs storing backups here (`roostack-guests`), links to other labs (`roostack-st1` to `roostack-st9`), and Roostack Cloud's relay (`roostack-relay`) |
| `/etc/fstab` | A line for each backup drive, marked `# Added by Roostack` |
| `/mnt/roostack-<drive>/` | Where backup drives are mounted |
| `/run/roostack-agent/agent.sock` | How Roostack talks to the agent (in a folder of its own, since the agent's sandbox can't write to `/run` itself) |
| `/run/roostack-agent/os-updates.log` | The last OS updates' output |
| `/run/roostack-agent/forwarding-<interface>` | A network interface's own forwarding setting, kept while the [lab's VPN](../settings/vpn.md) has turned it on, and put back afterwards |
| `/etc/apt/sources.list.d/roostack.sources` | Its `Suites:` line, when you accept a new series of Roostack |

??? note "Logs"

    Roostack and the agent log to the systemd journal:

    ```bash
    journalctl -u roostack -u roostack-agent
    ```

    A service's containers log to the `roostack` user's journal:

    ```bash
    sudo journalctl _UID=$(id -u roostack) -t roostack-<service>-<container>
    ```
