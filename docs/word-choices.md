# Word choices

Words to use, and the vaguer ones they replace, in every sentence people read: the UI, the help site, error messages, activity logs, and emails. The maintainer decided each one, on the date given. The grammar rules are in the "Writing" sections of [CLAUDE.md](../CLAUDE.md) and [CONTRIBUTING.md](../CONTRIBUTING.md), and approved before-and-after sentences are in [wording-examples.md](wording-examples.md).

The rule behind most of them: **say what actually happens** (2026-12-06). A short verb like "go" or "come" sounds natural but leaves the reader asking where, or whether their data is deleted or kept. Check the code before choosing the word.

## Use this, not that

| Use | Not | For | Example | Decided |
|---|---|---|---|---|
| deleted, removed, left on its disk where the lab can't reach it, moved to (a named place), stopped | go, goes, gone, go with | what happens to data, backups, keys, or records | "pi's backups will stay on nuc's disk, where the lab can't reach them once nuc is out", not "pi's backups on nuc will go with nuc" | 2026-12-06 |
| install | go on | updates being applied | "Roostack will install fix releases automatically", not "Fix releases will go on automatically" | 2026-12-06 |
| restore, be restored | come back | a restore from backups | "Roostack will restore the lab onto the new server", not "The lab will come back on the new server" | 2026-12-11 |
| reconnect | come back to | servers rejoining a controller | "The other servers will reconnect to it" | 2026-12-11 |
| continue | carry on | anything that keeps going, including the button | "You can leave this page: it will continue." | 2026-12-11 |
| keep adding to | carry on in, carry on with | a server backing up into another server's existing backups | "the new computer will keep adding to the old server's backups" | 2026-12-11 |
| migrated, copied, imported, is in (its data) | come, came, come across, come along, come with | what a migration or copy brings in | "nothing will be migrated twice", "its accounts are in its data" | 2026-12-11 |
| reserve | keep, stay kept | a name held for an account | "Roostack Cloud will reserve the name for your account for a year" | 2026-12-11 |
| (the server, the backup place, or the folder, by name or kind) | elsewhere, a copy elsewhere | where something is | "restore its services onto another server", "a backup away from it, such as online storage or a friend's lab" | 2026-12-11 |
| keep being updated with | follow | DNS records tracking an address | "the records will keep being updated with your home's addresses" | 2026-12-11 |
| deleted | tidied away | old backups pruned | "old backups the plan no longer keeps are deleted" | 2026-12-11 |
| stopped | away | a service that isn't running for a while | "Each service is stopped only for its last copy." | 2026-12-11 |
| protects against this | survives it | a backup that a failure can't reach | "Online storage, a friend's lab, or a server somewhere else protects against this." | 2026-12-11 |
| (what the page will do: open Home, show its settings, continue once you confirm) | carry on by itself | a page that moves on by itself | "This page will open Home by itself once Roostack is back." | 2026-12-11 |

## Fine as they are

- "go to Settings", "go ahead", "go back to how it was": an instruction or idiom, not an outcome.
- Traffic that goes through the lab or "the usual way", and email that goes to an address: literal movement to a named place.
- "*server* is gone", the name of the feature for a server that won't return, and "comes back" or "isn't coming back" for a server that's switched on again or won't be.
- Code comments can keep the SPEC's terms, such as "carrying on in another server's folder" (SPEC.md §6.9).
