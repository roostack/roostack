# Roostack

*Pronounced "Roost Stack".*

Roostack lets you self-host useful services (photos, passwords, git, media, and more) on your own hardware, with one-click installs, automatic HTTPS, backups, and updates, managed from a simple web interface.

> **Roostack is in early development.** It works, but expect rough edges, and keep another copy of anything you can't lose. See [TASKS.md](TASKS.md) for what's next and [SPEC.md](SPEC.md) for how each part works and why.

## How it works

- Every service runs in **rootless Podman containers**, managed by **systemd** through [Quadlet](https://docs.podman.io/en/latest/markdown/podman-systemd.unit.5.html) files.
- Roostack keeps your **desired state** (which services, which settings) as readable YAML files, generates the container and proxy config from it, and makes the host match.
- **Caddy** serves every service on its own subdomain with a wildcard HTTPS certificate. Services are private (LAN/VPN only) unless you make them public.
- Everything Roostack generates is plain text you can read, and Roostack tells you where it lives.

See [ARCHITECTURE.md](ARCHITECTURE.md) for the details.

## Where things live

| Path | What |
|---|---|
| `/var/lib/roostack/lab.yaml` | Lab settings: domain, DNS provider, paths |
| `/var/lib/roostack/services/<name>.yaml` | Your installed services and their settings |
| `/var/lib/roostack/packages/<name>/<version>.yaml` | The package file each installed service runs from, copied from the catalog at install |
| `/srv/roostack/services/<name>/` | Each service's data |
| `/srv/roostack/services/home-assistant/machine/` | Home Assistant's virtual machine, if you have it (SPEC.md §8.7): its disk (`disk.qcow2`), its firmware's settings, and `status.json`, which says how it's doing |
| `/srv/roostack/media/<name>/` | Large data (photos, videos); can be a separate disk |
| `/var/lib/roostack/home/.config/containers/systemd/` | Generated Quadlet files (`roostack-*`) |
| `/var/lib/roostack/home/.config/systemd/user/` | Generated slices (`roostack-*.slice`): Caddy's, which the kernel keeps in memory ahead of the services, the services' together, with their memory limit, and each service's own (SPEC.md §6.1, "Memory") |
| `/usr/lib/tmpfiles.d/roostack-zswap.conf` | Turns zswap on at boot (compressed swap in memory); an empty `/etc/tmpfiles.d/roostack-zswap.conf` keeps it off |
| `/usr/lib/systemd/system/{system,user}.slice.d/roostack-memory.conf`, `/etc/systemd/system/{user-<uid>.slice,user@<uid>.service}.d/roostack-memory.conf` | The memory kept for Roostack and Caddy on each slice above them, which the kernel needs before it honours theirs |
| `/var/lib/roostack/caddy/` | Generated Caddy config |
| `/var/lib/roostack/dns/names.json` | The names Roostack's own DNS server answers, on the server that runs it (SPEC.md §6.5.3); `roostack-dns.service` runs while it's there |
| `/var/lib/roostack-dns/` | Roostack's own DNS server's own folder (fixed, as are the names file's path and its socket, `/run/roostack-dns/`, which its systemd units name): the home addresses that asked it in the last week |
| `/var/lib/roostack/cloud/` | The lab's link to Roostack Cloud, if it has one (the controller only): its key and certificate, and a log of its requests |
| `/var/lib/roostack/local-packages/<name>/` | Packages the Owner added themselves ("Add your own"): one version each, with its logo; backed up |
| `/var/lib/roostack/catalog/` | What can be installed: packages fetched from the service registry and checked against its signed index (the controller only; not backed up) |

All of these can be changed in `lab.yaml`. The defaults are in [internal/config/config.go](internal/config/config.go).

## Running `roostack` commands on a server

Most commands (`backup`, `apply`) work on the `roostack` user's files and containers, so run them as that user:

```bash
sudo -u roostack roostack backup snapshots
```

Roostack runs containers through the `roostack` user's own systemd manager (rootless Podman), which `systemctl --user` finds through `XDG_RUNTIME_DIR` (`/run/user/<uid>`, where its D-Bus socket is). `sudo -u` doesn't set it, so `roostack` sets it itself when it runs as the `roostack` user. Other programs still need it, for example `sudo -u roostack XDG_RUNTIME_DIR=/run/user/$(id -u roostack) systemctl --user status 'roostack-*'`.

`roostack user`, `backup`, and `apply` can also be run with plain `sudo`: started as root, they run themselves again as the roostack user, with its systemd session, so root never opens files the roostack user could have replaced with a link. `roostack node join` runs as root, joins as roostack, and only restarts the service as root. See the help's [command line page](help/docs/reference/cli.md).

## Requirements

- A dedicated machine running **Debian 13**, on x86_64 or ARM64 (ARM mini PCs and cloud servers that run Debian's own images). Raspberry Pi and Ubuntu 26.04 support are planned.
- For web addresses with HTTPS, either a domain you own, with a DNS provider Roostack supports (Cloudflare, Amazon Route 53, Porkbun, Gandi, GoDaddy, Namecheap, or Spaceship), or a free roost.ac name through Roostack Cloud.

## Installing

One command on a fresh Debian 13 installs it from Roostack's signed apt repository:

```bash
curl -fsSL https://dl.roostack.cloud/install.sh | sudo sh
```

[scripts/install.sh](scripts/install.sh) checks the system, fetches the release key and checks it against the SHA-256 written into the script, adds the package source (`/etc/apt/sources.list.d/roostack.sources`, signed by `/usr/share/keyrings/roostack-archive-keyring.gpg` only), and runs `apt install roostack`. The help's [Install Roostack](help/docs/start/install.md) gives the same steps by hand. At the end, the installer shows the setup page's address on the home network (`https://<server>:8443`, with its own certificate and that certificate's fingerprint to check) and the setup code; an SSH tunnel to `127.0.0.1:8480` works too (SPEC §6.3.2).

## Development

[CONTRIBUTING.md](CONTRIBUTING.md) has the whole of it: building, testing, the dev VM, the conventions, and where to start reading. In short, you need:

- Go 1.26 or newer (the module's minimum; CI and releases build with Go 1.27.5);
- Node 20 or newer for the package editor's tests, which `make test` runs;
- [uv](https://docs.astral.sh/uv/) to build the help site (without it, Roostack builds without its help pages);
- restic so that the backup tests run rather than skip (CI uses 0.18.0).

```bash
make build   # builds the help site, then bin/roostack and bin/roostack-agent
make test    # runs the editor's tests, then go test ./...
make golden  # rewrites generator golden files after an intended change
```

**Platforms.** Roostack runs on Debian 13 (x86_64 or ARM64), but you can work on it from Linux or a Mac: the code builds, vets, and tests natively on both, and the tests that need Linux skip on a Mac and say why. `make build` always writes Linux binaries (for your machine's processor, or `GOARCH=arm64` or `amd64`), so on a Mac use `go run ./cmd/roostack …` for the commands below. Anything about Podman, systemd, networking, drives, or Roostack's sandbox needs a real Debian 13 host, which `scripts/dev-vm.sh` gives you as a VM under QEMU on Linux or macOS: `scripts/dev-vm.sh up`, then `install` to build and install Roostack in it, `ui` to reach its pages, and `test` to run the whole suite there (CONTRIBUTING.md has the details).

The help site is in [help/](help/): Markdown pages built with [Zensical](https://zensical.org), embedded in Roostack at `/help/`. Preview it while writing with `cd help && uv run zensical serve`.

Useful commands that work without a Roostack host:

```bash
# Check package files (the registry's, or the test fixtures here)
bin/roostack validate internal/testdata/packages/*/*-roostack.*.yaml

# See exactly what Roostack would generate for a service: its defaults in an
# example lab, or with -lab and -instance, a given lab and service
bin/roostack render -package internal/testdata/packages/immich/2.1.0-roostack.1.yaml
```

Run the web UI locally against a throwaway state directory: point `paths` in a copy of `docs/examples/lab.yaml` at a temp dir and run `bin/roostack serve -lab <file> -listen 127.0.0.1:8480` (Linux).

To try it on a Debian 13 VM, use `scripts/dev-vm.sh` as above; it runs [scripts/dev-install.sh](scripts/dev-install.sh) in the VM (development only; the real installer is [scripts/install.sh](scripts/install.sh), which can be pointed at a test repository with `ROOSTACK_REPO`, `ROOSTACK_SUITE`, and `ROOSTACK_KEY_SHA256`).

### Continuous integration

GitHub Actions ([.github/workflows/ci.yml](.github/workflows/ci.yml)) checks every pull request and every push to `main`, on Ubuntu 24.04 with Go 1.27.5:

- `make vet`: `go vet` and gofmt;
- staticcheck, with its default checks less ST1005 ([staticcheck.conf](staticcheck.conf)), since errors people can fix are whole sentences;
- `go test ./...` with restic 0.18.0 (Debian 13's, downloaded from restic's release and checked against its SHA-256) so that the backup tests run rather than skip, and the package editor's JavaScript tests;
- `make help`, the help site's strict build, so that a broken link will fail a pull request rather than a release;
- the files Python generates (CONTRIBUTING.md, "Regenerating files"), made again and compared with what's committed;
- shellcheck on every shell script and actionlint on the workflows;
- govulncheck, which fails only on a vulnerability the code can reach; it also runs every Monday on `main`, as new vulnerabilities are found in code that hasn't changed.

It needs no secrets. The tools' versions, Go's among them, are in [.github/versions.env](.github/versions.env), which every job reads, as do the release scripts. Actions are pinned by commit, with the release beside each in a comment. Dependabot ([.github/dependabot.yml](.github/dependabot.yml)) will propose updates to the actions and Go's modules once a month, one pull request for each; the versions file is updated by hand.

Pushing a tag like `v1.2.3` runs the release workflow ([.github/workflows/release.yml](.github/workflows/release.yml)): it builds the release twice in a pinned Debian 13 image, checks both builds are identical, and, once a reviewer approves, signs `SHA256SUMS` with the release key's subkey. `make release` builds the same files from a checkout of the tag, and `make verify-release VERSION=1.2.3` checks a published release against its tag: its signature, then a rebuild in the same image, file by file. See [docs/RELEASING.md](docs/RELEASING.md).

The release workflow then calls [.github/workflows/apt-publish.yml](.github/workflows/apt-publish.yml), which checks the files' signature, uploads them to `dl.roostack.cloud/releases/<version>/`, and adds the packages to Roostack's apt repository at `apt.roostack.cloud` ([scripts/build-apt-repo.sh](scripts/build-apt-repo.sh), SPEC §7.2). It runs in the `release` environment too, so a reviewer approves it separately; the bucket's credentials are used nowhere else.

## Project documents

- [CONTRIBUTING.md](CONTRIBUTING.md): how to build, test and change Roostack, and what to read first
- [SECURITY.md](SECURITY.md): how to report a vulnerability in Roostack or Roostack Cloud
- [CODE_OF_CONDUCT.md](CODE_OF_CONDUCT.md): how we treat each other
- [PLAN.md](PLAN.md): the project brief
- [CLAUDE.md](CLAUDE.md): how AI agents work on the project
- [SPEC.md](SPEC.md): how each part works now, and why
- [TASKS.md](TASKS.md): what's next
- [ARCHITECTURE.md](ARCHITECTURE.md): how the code fits together
- [help/](help/): the help site, for people running Roostack
- [docs/ASSUMPTIONS.md](docs/ASSUMPTIONS.md): things the code assumes that haven't been verified on a real host yet
- [docs/examples/lab.yaml](docs/examples/lab.yaml): an example lab config
- The packages are in their own repository, [`roostack/services`](https://github.com/roostack/services); labs fetch its signed index ([docs/REGISTRY-KEYS.md](docs/REGISTRY-KEYS.md) for the keys)

## Licence

Roostack is under the [Apache License 2.0](LICENSE) (SPEC §3.3). The services it installs keep their own licences, and the software Roostack is built from is listed in [THIRD_PARTY.md](THIRD_PARTY.md).
