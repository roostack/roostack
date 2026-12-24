# The registry's watcher

`roostack registry watch` reads free sources of security problems every 6
hours in the service registry's CI. It matches them to the registry's
packages and drafts advisories for a maintainer to approve
(docs/RED-BUTTON-PLAN.md §10.1, SPEC.md §6.16 "phase 4"). It never
publishes anything: a draft is a pull request, and merging it is the
approval.

## What it reads

| Source | What for |
|---|---|
| GitHub's advisories for each package's `about.source` repository | The app's own problems, with the version ranges they affect |
| GitHub's advisories for Caddy, CrowdSec, restic and Roostack | Roostack's own parts: a person decides which Roostack releases they affect (`affects: roostack`) |
| CISA's list of known exploited vulnerabilities | "Being used in attacks", and new entries naming something the registry has |
| CrowdSec's virtual-patch rules (the Hub's index) | A new rule usually means a public exploit; new rules naming something the registry has |
| EPSS | How likely each problem is to be exploited, to sort them |
| OSV, for the library versions in `boms/` | Exact matches inside the images |
| The release notes of packages whose `about.source` is on Codeberg | Forgejo's security fixes (below) |

Not read yet: VulnCheck's list (it needs an account), oss-security,
projects' own feeds beyond GitHub and Codeberg, and packages whose source
is elsewhere. Each run's notes say what it couldn't read.

**Codeberg — as built (2026-11-19), the maintainer's request:** Forgejo,
which the maintainer's own lab runs on the internet, was a blind spot.
Codeberg has no security advisories to read (its API answers 404 for
them, and OSV has nothing for Forgejo), but Forgejo's release notes list
its security fixes under a "Security bug fixes" entry. For a package
whose source is on Codeberg (`forgeHosts` in `forge.go`), the watcher
reads the repository's releases (`/api/v1/repos/<repo>/releases`), follows
a release whose text only points to its notes file ("See …/15.0.12.md",
read raw), and takes the entries under any heading or entry naming
security (`SecurityFixes`). A release since the last run with any is a
weak match, `codeberg.org/forgejo/forgejo@v15.0.12`, for the registry's
older versions on the same major line (a release fixes its own line:
15.0.12 for 15.0.x, 17.0.2 for 17.0.x), since the notes don't say how
serious each problem is. The update bot reads the same notes to say what
an update fixes (REGISTRY-UPDATES.md, "Security fixes").

## What is drafted

A draft asks a person to stop what they're doing, so the watcher writes one
only for a problem that Owners should hear of before the app's next update.
A problem must affect a version the registry has, exactly, and meet one of
three rules (`rules.go`):

- **own:** the app's own advisory, critical in Roostack's meaning (anyone on
  the network can use it, without an account or anyone's help, and it
  reaches data or the system).
- **exploited:** it's being used in attacks, wherever in the image it is: it's
  on CISA's list, or CrowdSec has a virtual-patch rule for it.
- **soon:** attacks are likely very soon. Anyone on the network can use it
  without an account or anyone's help, and it lets them run code (its CVSS
  vector has both confidentiality and integrity high) or read data with
  nothing else needed (confidentiality high and attack complexity low). As
  well as that, one of these is true:
  - it's in **a part that visitors reach** before signing in, and it was
    published in the last 30 days;
  - it's in such a part, however old it is, and there's **a sign**: EPSS gives
    it a 10% chance or more of being exploited in the next 30 days, or an
    exploit is public (its record links to one, or its CVSS 4 vector says so);
  - it's in any other library, it was published in the last 30 days, and
    there's a sign.

**The parts that visitors reach** are the registry's own list,
`watch/parts.yaml`: languages' runtimes, web servers, web frameworks, and
sign-in libraries. A runtime counts only in packages whose `built_with:`
names it, since many images carry a second Node.js or Go program that no
visitor reaches. OSV knows nothing about PHP, nginx, or Node.js by the
package URLs that Syft gives them, so the list also says what to ask OSV
about instead (Bitnami's records). A new part needs only a line there, not a
Roostack release.

**Why a new problem in such a part needs no sign:** there isn't one yet on the
day that matters. PHP's CVE-2026-109618 had an EPSS score of 5% on its first
day and 12% on its second, and was on CISA's list on its fifth. The 30 days
allow for a record that reaches OSV late (Django's GHSA-c7wh took ten days)
and for a package added with an old version.

**What isn't drafted:** any other problem in a library inside an image. Only
the app's project can update it, the update bot will propose the new image
when it does, and nobody is asked to read it. The watcher remembers it
(`known` in its state) and drafts it if it's used in attacks later, if its
EPSS score rises past 10% while it meets the rest of a rule, or if another
package turns out to have it.

**Tried on the registry's history** (each day from 2026-10-29 to 2026-12-24,
with that day's packages, lists, and EPSS scores): 45 drafts, 8 of them on the
first day, instead of the 73 pull requests that drafting every critical match
had opened. By rule, that's 11 by **own**, 13 by **exploited**, and 21 by
**soon**. Six of the 15 drafts that were merged had mattered, and all six are
among the 45; the other nine were about certifi and Pillow. From 2026-10-20,
the rules drafted PHP's problem of that week on the day it was published, and
the Brotli decoder's in Node.js four days before CISA listed it.

## What a draft is

- **One problem is one draft,** whichever packages it affects: records that
  share an ID are one problem (OSV's, Debian's, and Bitnami's of one CVE), and
  problems found in the same run in one part, or in one library when they're
  being used in attacks, are drafted together, as one release will fix them.
- It's written into `advisories/<YYYY-NNNN>.yaml` with a comment saying that
  it's a draft, and the summary gives its pull request's branch, title, and
  text, which starts with why it can't wait. The branch is named after the
  problem (`watch/CVE-2026-109618`), so a draft that someone closed isn't
  opened again. Its number is never used again either.
- When it's critical and being used in attacks it's **urgent**, and the CI
  sends a push notification through ntfy.
- **Severity** is suggested from the CVSS vector: critical only when
  anyone on the network can use it without an account or anyone's help,
  and it reaches data or the system. The maintainer checks it against how
  Roostack runs the app (its private paths stay private).
- **Nothing twice:** the state keeps every problem handled, by each of its
  IDs, with the packages it was drafted for, and published advisories are
  matched by their CVEs and link. The first run looks back 30 days (`-since`)
  for the apps' own advisories, and later runs look back to the run before.

## The digest

What needs a person's decision and can't be drafted waits in the state's
`pending` for the digest (`digest.go`):

- an app's own advisory that's rated high, or that doesn't say which versions
  it affects;
- an advisory about one of Roostack's own parts, since a person decides which
  Roostack releases it affects;
- a problem being used in attacks that's matched only by a product's name,
  or one whose published advisory doesn't say that it's being used in attacks;
- a problem that's being used in attacks now, and that you'd dismissed or the
  watcher had rated low before.

Libraries inside images, and their base systems' packages, are never in it.
An entry leaves it once an advisory about it is published or the registry's
newest version isn't affected any more.

It's **one issue**, labelled `security-digest`, that's rewritten each Monday
(`.github/watch-digest.sh` in the registry), with a comment that links what's
new, since GitHub tells nobody about an edit. **Closing it says that what it
lists needs nothing**: it opens again only for something it didn't list, and
it closes by itself when nothing is left. A problem in it that's being used in
attacks, or is critical in one of Roostack's own parts, doesn't wait for
Monday: the issue is rewritten at once, and the maintainers' phones hear of it
(`tell` in the run's summary). It ends with the update bot's pull requests
that are stuck (REGISTRY-UPDATES.md, "Stuck updates").

Considered: a new issue each week (they stayed open, each repeating the one
before), and listing libraries in a collapsed section (hundreds of entries
that nobody could act on).

## The workflow in roostack/services

`.github/workflows/watch.yml` runs every 6 hours, on Mondays for the digest,
and by hand (**Run workflow**, choosing the watcher or the digest). Every 6
hours, it runs the watcher, opens a pull request for each draft, and pushes an
urgent one to ntfy. Considered: every hour, which found nothing sooner that
mattered, as the sources themselves take hours or days.

**The state** is `watch/state.json` on a branch of its own, `state`, which
holds nothing else, so the watcher's commits aren't among `main`'s
(`.github/watch-state.sh`). The first run finds no branch: it starts from
`main`'s copy if there's one, or from nothing, and makes the branch. If GitHub
can't be asked, the run fails rather than start from nothing. The state is kept
when something in it other than the time changes, or once a day.

An issue holds at most 65,536 characters, so the registry's
`tools/fit-digest.sh` keeps as many entries as fit and links the state for the
rest. The workflow's header says how to set it up:

- the variables `ROOSTACK_BINARY_URL` and `ROOSTACK_BINARY_SHA256`, as for
  Publish, naming a Roostack release newer than 0.2.0 (`-decided`, and the
  rules above);
- the secret `NTFY_URL`, the maintainers' topic, such as
  `https://ntfy.sh/<a long random name>`;
- the secret `WATCH_TOKEN`: a fine-grained token for the repository with
  contents, pull requests and issues write. Pull requests opened with the
  workflow's own token don't start other workflows, so without it
  Publish's checks won't run on the drafts.

## Bills of materials

Syft lists what each image holds: its libraries, OS packages, and the
runtimes it recognises (`pkg:golang/stdlib`, `pkg:generic/node`). The
registry keeps that, cut down to each one's name, version, type and
package URL, as `boms/<package>/<version>/<image>.json` (about 120 KB an
image), for each package's newest version (branch `boms` in the
maintainer's checkout, 2026-10-23, not pushed):

- `roostack registry images -missing -newest` lists the images still
  without one, with the file each goes in.
- `.github/get-syft.sh` puts a pinned Syft release in place, checked by
  its SHA-256; `.github/scan-boms.sh` scans each image for linux/amd64
  and writes the files.
- **On a pull request,** Publish scans the new versions' images and runs
  `roostack registry bom-check -only <those versions>`, writing to the
  run's summary what an image has that `built_with:` doesn't name, and
  what `built_with:` names that Syft found nothing for (it may be bundled
  or built in). It never fails the check: a maintainer decides.
- **After a merge,** the Bills of materials workflow scans the same way
  and commits the files to `main`; run it by hand for the first ones.

`built-with.yaml` says which package URLs show each name (a URL ending in
`/` or `*` is a prefix); a name with none isn't compared. SQLite's library
is in nearly every image, so SQLite isn't compared. Syft runs only in the
registry's CI, never on labs (the maintainer's answer to question 10).
