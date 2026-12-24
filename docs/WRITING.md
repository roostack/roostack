# Writing for Roostack

How to write every sentence people read: the UI, the help, error messages, activity logs, emails, and the project's documents. The maintainer decided these rules, and they apply to new and changed text. Older text doesn't all follow them yet, so fix a sentence when you're changing it anyway, and leave the rest alone.

## The basics

- **British English** (colour, licence) in short, plain sentences.
- **No jargon** for people running Roostack, but the exact detail one click away ("Details", "Manage", "Tell me more").
- **Say what happened and what to do next.**
- **One name for one thing, everywhere.** The backup plan has a "main backup", "backup 3", and an "extra backup". In the project's documents, "the maintainer" runs the project, and "the Owner" is the top role in a lab.

## Tenses

| For | Use | Example |
|---|---|---|
| What will happen, above all after something a person might do | The future | Roostack will keep the service stopped until you choose. |
| What's happening now | The present continuous | Immich is starting again on server-1. |
| A state, a past result, or an instruction | As it comes | Immich is stopped. Its restore didn't finish. Choose what to do. |
| A routine, what Roostack is, a fact that always holds, or a check's name | The present simple | Every minute, Roostack checks that each service answers at its address. |

- **No present simple for a single action.** "Immich starts again" sounds generated.
- **Help for a package's fields takes the future,** since it says what will happen once a package uses the field: "Roostack will create a random value".
- **A hint under a choice or a field may be a phrase without a verb:** "One of your lab's services, such as a blog."
- **"Roostack will" at most once in a paragraph or a group of choices.** After that, name the thing: "Immich will be backed up first."

## Sentences

- **Join two short statements, not three.** Two clipped ones usually want an "and", a "so", or a colon between them. With a third, start a new sentence, and give what to do a sentence of its own.
- **Commas where grammar needs them, not for a pause.**
  - None before a clause of purpose ("once the current job has finished so that it isn't interrupted"), before "because" after the main clause, or before an "or" between two things ("tomorrow or as soon as you change the address").
  - Keep one after an opening clause, before "so" when it means "and so", around a "which" or "where" that adds detail, and wherever leaving it out would let the sentence be misread.
  - Move a phrase rather than fence it off: "Unlink from either side whenever you like".
- **The Oxford comma** in a list of three or more: "stop the service, turn its addresses off, and say so on its page".

## Words

**Say what actually happens.** A short verb like "go" or "come" sounds natural but leaves the reader asking where, or whether their data is deleted or kept. Check the code before choosing the word. Add a row here when the maintainer decides another.

| Use | Not | For | Example |
|---|---|---|---|
| sign in, sign out, signed in, sign-in page | log in, log out, logged in, login page | getting into Roostack or a service | "They'll choose their own password when they next sign in." |
| account, username and password, API token or key, access details (whichever is true) | a login | what someone or something signs in with | "a network share, with its own username and password" |
| deleted, removed, left on its disk where the lab can't reach it, moved to (a named place), stopped | go, goes, gone, go with | what happens to data, backups, keys, or records | "pi's backups will stay on nuc's disk, where the lab can't reach them once nuc is out", not "pi's backups on nuc will go with nuc" |
| install | go on | updates being applied | "Roostack will install fix releases automatically", not "Fix releases will go on automatically" |
| restore, be restored | come back | a restore from backups | "Roostack will restore the lab onto the new server", not "The lab will come back on the new server" |
| reconnect | come back to | servers rejoining a controller | "The other servers will reconnect to it" |
| continue | carry on | anything that keeps going, including the button | "You can leave this page, and it will continue." |
| keep adding to | carry on in, carry on with | a server backing up into another server's existing backups | "the new computer will keep adding to the old server's backups" |
| migrated, copied, imported, is in (its data) | come, came, come across, come along, come with | what a migration or copy brings in | "nothing will be migrated twice", "its accounts are in its data" |
| reserve | keep, stay kept | a name held for an account | "Roostack Cloud will reserve the name for your account for a year" |
| the server, the backup place, or the folder, by name or kind | elsewhere, a copy elsewhere | where something is | "a backup away from it, such as online storage or a friend's lab" |
| keep being updated with | follow | DNS records tracking an address | "the records will keep being updated with your home's addresses" |
| deleted | tidied away | old backups pruned | "old backups the plan no longer keeps are deleted" |
| stopped | away | a service that isn't running for a while | "Each service is stopped only for its last copy." |
| protects against this | survives it | a backup that a failure can't reach | "Online storage, a friend's lab, or a server somewhere else protects against this." |
| what the page will do: open Home, show its settings, continue once you confirm | carry on by itself | a page that moves on by itself | "This page will open Home by itself once Roostack is back." |

These are fine as they are:

- "Go to Settings", "go ahead", and "go back to how it was": an instruction or an idiom, not an outcome.
- Traffic that goes through the lab or "the usual way", and email that goes to an address: it really does move to a named place.
- "*server* is gone", the feature for a server that won't return, and "comes back" or "isn't coming back" for a server that's switched on again or won't be.
- Another program's own words, such as a button called "Log in", and an "SSH login" to a server's Linux account.
- The SPEC's terms in code comments, such as "carrying on in another server's folder" (SPEC.md §6.9).

## Examples

All approved by the maintainer.

| What it shows | Before | After |
|---|---|---|
| Future | The lab has no recovery key yet: it's made with the first backup. | The lab has no recovery key yet: Roostack will make one with the first backup. |
| Future | They choose their own password when they next log in. | They'll choose their own password when they next sign in. |
| Continuous | Roostack Cloud has suspended this lab's relay: (reason). Public services don't come through it. | Roostack Cloud has suspended this lab's relay: (reason). Public services aren't coming through it. |
| Continuous, and "so" | Roostack can't reach server-2, where Immich ran: it's restored without stopping it there | Roostack can't reach server-2, where Immich ran, so it's restoring Immich without stopping it there |
| Joined | DNS changes can take a few minutes. Roostack checks again by itself. | DNS changes can take a few minutes, and Roostack will check again by itself. |
| Joined, with a colon | Copy your files first; switching copies only what changed since. | Copy your files first: when you switch, Roostack will copy only what's changed since. |
| Says who acts, and the Oxford comma | Roostack stops the service and turns its addresses off, and says so on its page, under Needs attention and by email. | Roostack will stop the service, turn its addresses off, and say so on its page, under Needs attention, and by email. |
| A hint as a phrase | It will go to one of your lab's services, such as a blog. | One of your lab's services, such as a blog. |
| Fine: a state, then an instruction | That backup isn't there any more. Choose another. | (unchanged) |
| Fine: a routine | Every minute, Roostack checks that each service answers at its address, and tells you when one stops. | (unchanged) |
