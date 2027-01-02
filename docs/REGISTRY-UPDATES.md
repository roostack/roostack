# The registry's update bot

How the service registry finds new versions of its apps and proposes them
(SPEC.md §8.3.8, "An update bot in the registry"). Built in two parts:
finding and proposing (as built, 2026-10-28), then testing each update on
a real lab and merging the safe ones by themselves (as built, 2026-11-07).

## Who does what — Locked (2026-10-28), the Owner

**The facts in Roostack, the GitHub work in the registry's workflow.**
`roostack registry updates` (`internal/registry/updates`) decides what
each package could update to and writes the new revision; the registry's
Updates workflow and `.github/open-updates.sh` open the pull requests,
label them, and close superseded ones. The rules for each package are data
in the registry (`updates.yaml`).

- **Why the facts are Go:** labs need the same code for "follow upstream"
  (§8.3.8 part 2: list a repository's tags, pick the newest release the
  policy allows, resolve its digest, check its processors), and the bot's
  idea of a patch must be the labs' (`pkgspec.UpdateKind`), since what
  merges by itself depends on it. Registry access (`imagecheck`, with
  Docker Hub's, GHCR's and quay.io's anonymous logins and rate limits) and
  the package format (`pkgspec`) were already Go; the registry runs a
  signed, checksum-pinned release, so the code that writes packages stays
  on that one audited path.
- **Why the rest is the workflow's:** branches, pull requests, labels,
  schedules and merge rules are what's most likely to change, and they
  change there without a Roostack release.
- **Considered:** all of it as a script in the registry (the Owner's first
  thought, for flexibility): faster to change, but it would duplicate
  parsing and registry access without their tests, and read versions
  differently from labs.

## What it finds — as built (2026-10-28)

For each package's newest version:

- **The app's containers** are those whose tag carries the app's version
  (`v3.3.3`, `15.0.10-rootless`): the tag becomes a template
  (`v{version}`, `{version}-rootless`). Other images (Immich's Postgres)
  are sidecars, checked only for rebuilds. All 23 packages' images
  followed this at the start; Plex's tags end in a build hash, so its rule
  says `{version}-*`.
- **A new version:** the newest tag of the first app container's
  repository that fits the template, with the same number of
  dot-separated numbers as the app's version (so `3.4.0-rc.1` and
  `3.4.0-cuda` never count), newer by `pkgspec.CompareVersions`, allowed
  by the package's rule, and present for every app container. Two and three
  numbers count as the same (2026-12-27): BookStack's `v26.12` follows
  `v26.09.3`, and was missed until `v26.12.1` came nine days later. A
  two-number tag beside a three-number one of the same line (`1.36` beside
  `1.36.0`) moves along the line's releases, so it's never a version.
  Roostack's own pins (`CheckPins`) still need the same number. A version
  that's one number is a date (PhotoPrism's `261007`), so it needs as many
  digits: PhotoPrism's old tags (`20220121`) would otherwise look newer.
  It becomes `<version>-roostack.1`.
- **A rebuild:** an image whose tag now points to another digest (a
  project rebuilt the same version, often for its base OS, and may delete
  what the package pins, as quay.io did with HedgeDoc's on 21 October). It
  becomes the next revision of the same version. With a new version,
  sidecars' rebuilds come along.
- **Processors:** a new digest must have every processor Roostack runs on
  (amd64, arm64) that the pinned one had; otherwise the package is skipped,
  saying so.
- **The new file** is the newest version's text with only the version, the
  images, and the date in a "digests looked up" comment changed, so its
  comments stay; it must parse as a package (`pkgspec.Parse`) before it's
  written.
- **The kind** is `Package.UpdateKind(from, to)`, as labs read it: patch,
  minor, major, `other` (versions that aren't numbers), or `revision` for a
  rebuild. Since 2026-12-27 a fourth number (Plex's) is part of the patch, a
  leading zero (BookStack's and Pi-hole's months) is read as the number, and
  a package with `versioning: date` has no majors between dates (SPEC.md
  §8.3.5). A new revision keeps the field, as it's written from the newest
  file.

A package it can't decide about (no image carries the app's version, a
registry error, a lost processor) is listed with why, not proposed.

The first run against the real registry (2026-10-28, read-only) found 16
updates in about five minutes, and two written for real (Audiobookshelf
2.37.2, a patch, and Immich 3.3.5, its two app images together) passed the
registry's full check, image checks included.

## The rules: `updates.yaml`

At the registry's root. The index's build doesn't read it, so a rule never
changes what labs see; `roostack registry updates` refuses a rule it
doesn't understand.

| Rule | Does |
|---|---|
| `track: minor` | Only versions with the same major (Forgejo's long-term support line, 15) |
| `track: patch` | Only versions with the same major and minor |
| `ignore: [2.1.0]` | Never proposes these app versions (a known bad release) |
| `tags: {app: "{version}-*"}` | How a container's tag is made from the app's version, by container name; `*` is anything but a hyphen, so Plex's `-amd64` and `-arm64` variants don't match |
| `rebuilds: false` | Leaves rebuilt images alone |
| `hold: true` | Nothing at all for the package |
| `reason:` | Why, for whoever reads the rule later |

## The workflow — as built (2026-10-28), in roostack/services

`.github/workflows/updates.yml`, every 6 hours (and by hand): it gets the release
named by the binary variables (as Publish and Watch do), runs
`roostack registry updates -write`, and `.github/open-updates.sh` opens a
pull request for each update from its own branch,
`update/<package>/<version>`, holding only its new file. The pull request
says what changed (each image, its old and new digest, whether it was
rebuilt), links the project's notes for the version when the package names
them, and is labelled `update` and `update:<kind>`. An update whose pull
request someone closed is left alone, so a rejected update isn't opened
again. An open one is left alone too, unless main has moved on and would now
propose a different file (a hand-made revision the update would otherwise
undo; the date in the digests comment doesn't count): the bot then writes the
branch again from main and updates the pull request, which starts its checks
again, unless a person made the branch's last commit (2026-11-07). A branch a
run pushed before failing, without its pull request, gets one (the Watch
workflow does the same, after its first runs wedged on one, 2026-10-29). When
a newer update of a
package comes, the older one's pull request is closed and its branch
deleted. Packages it couldn't decide about go into the run's summary.

Set up: the binary variables naming Roostack 0.1.1 or newer, and the
secret `WATCH_TOKEN` (the Watch workflow's), since pull requests opened
with the workflow's own token don't start Publish's checks.

## Testing each update on a lab, and merging the safe ones — Locked (2026-10-28), the Owner; as built (2026-11-07), in roostack/services

**The update test runs in a Debian 13 VM on GitHub's runner** (the
Owner's choice; GitHub's Linux runners offer KVM). `.github/update-test/run.sh`
boots Debian's cloud image under QEMU and installs the released Roostack from
`apt.roostack.cloud`. `drive.py` then goes through Roostack's own pages and
commands, as a person would:

1. Give the lab a test address, `lab.localhost`, with `sudo roostack
   test-address` (SPEC.md §6.6, "A test address for throwaway labs"), and
   wait until Caddy serves Roostack's pages there with its own certificates.
   Names under `.localhost` always mean the computer itself, so there's no
   DNS to fake. On a Roostack from before the command, this step is skipped
   (but see below).
2. Make an Owner with `roostack user add`, sign in, set up two-factor, and
   finish the wizard, leaving backups for later (the address step is done on
   a test address).
3. Install the version labs can install now (`from.sh`: the newest in the
   published index that isn't withdrawn or `image_gone`), as one of the
   Owner's own packages, with made-up settings, and wait until it's healthy.
4. For a package with data: `roostack backup init` and `backup run`.
5. Update it to the pull request's version through the service's page, the
   path every lab will take, migrations included, wait for the update's job
   to finish (a failed job fails the test), and wait until it's healthy. The
   version in the instance file changes well before the job ends, so it isn't
   enough on its own.
6. For a package with data: `roostack backup restore <service>` from the
   backup taken before the update, and wait until it's healthy again.
7. Report each step and its time in the run's summary.

**Healthy** means the service has finished setting up, every container is up
and passing its health check, each of its ports answers with something other
than a server error, each of its addresses does too through Caddy, with a
certificate that Caddy's own authority signed for that name (since
2026-11-17, on a lab with a test address), and all of that lasts 30 seconds.
It doesn't check that the app's data came through the update or the restore.

**When labs can't install any version** (HedgeDoc's image gone, and its only
version with it), it installs the update itself and skips step 5, so that
a rebuild can still fix a package whose image has gone.

**A package that needs the lab's own sign-in** (`sso: required: true`, as
Outline: it has no sign-in of its own, so Roostack installs it only on a lab
with an address) **is tested on the test address** (2026-11-17, the Owner),
like any other. **On a Roostack from before `roostack test-address`,** the
test's lab has no address: `drive.py` then asks `needs-address.sh` whether
the package needs one, and if it does, it stops with exit status 3, and the
test passes with a
notice and a summary saying it wasn't tested, so a person checks the update
and it never merges by itself. Considered: failing the test (every update of
such a package would fail the same way, with nothing to fix) and giving the
test's lab a real address from Roostack Cloud's test environment (an
account's credentials in the registry's CI, and a Let's Encrypt certificate
every run). The test doesn't sign in to the app: that would need the app to
trust Caddy's root (SPEC.md §6.6, left for later).

**What merges by itself** (the Owner's choice): an update labelled
`update:patch` or `update:revision` (a rebuild of the same version), of a
package the Roostack project maintains (Official or Less tested), once the update test and Publish's check have passed.
`.github/update-merge.sh` waits for Publish's check and merges, so GitHub's
auto-merge and a protected `main` aren't needed for this (a change from the
first plan). It also regenerates the update from `main` and leaves it for a
person if the file differs, since an update written before a hand-made revision
would otherwise undo that revision for labs. Minor, major and `other` updates,
and community packages, wait for a person, except a minor that fixes a
known security problem (below). **The repository variable
`UPDATES_AUTO_MERGE` must be `true`**; without it, the test still runs and
nothing merges.

## Security fixes — as built (2026-11-19), the maintainer's request

An update that fixed a security problem waited for a person like any minor:
Outline 1.13.0 passed its test on 2026-11-15 and was still waiting four
days later. Now `roostack registry updates` says what each new app version
fixes (`Update.Fixes`, from `watch.Feeds.Fixes`): the advisories of its
source on GitHub that affect the old version and not the new, or its
releases on Codeberg after the old version, up to the new one, whose notes
list security fixes (REGISTRY-WATCH.md, "Codeberg"). A rebuild is the same
version, so nothing is looked up. A lookup that fails says so
(`fixes_unknown`) and the update is still proposed.

- `open-updates.sh` labels such an update **`security`** and lists the
  problems in its description. One already open that turns out to fix a
  problem (an advisory published since) gets the label and a comment, and
  its update test is started again so it can merge.
- `update-merge.sh` merges a **minor** labelled `security` of such a
  package once its test and Publish's check have passed. It doesn't trust
  the label: its own run of `registry updates` on `main` must find a fix
  for that version again. Majors still wait for a person, as a major can
  need settings or a migration the test doesn't show.

## Stuck updates — as built (2026-11-19), the maintainer's request

Nothing said when an update stopped: Uptime Kuma 2.5.12, a patch, failed
its test on 2026-11-17 and sat there. Every 6 hours, after opening pull
requests, the Updates workflow runs `.github/stuck-updates.sh notify`: an
update whose test failed, or one that has waited for a person for more
than three days, is pushed once to the maintainers' phones through ntfy
(`NTFY_URL`) and labelled `stuck: test failed` or `stuck: waiting` so it
isn't pushed again (removing the label lets it be pushed again later).
The weekly security digest ends with the same list
(`stuck-updates.sh digest`).

**Left for later:** ARM (SPEC §8.3.8 leaves this open), checking that an
app's own data survives the update, rather than only that the app is healthy,
and signing in to an app through the lab's sign-in page.

## Not yet

- **Follow upstream per service** (§8.3.8 part 2), on labs: the same
  finding code, run by the controller on its update schedule.
- **New packages' revisions with changes beyond images:** an app version
  needing new settings or environment is still written by hand; the update
  test is what catches one that doesn't start.
