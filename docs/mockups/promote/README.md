# Promotion: running the lab from another server

`promote.html`: a server's own page, at `https://<its address>:8443`, in
three states: as now (its controller answers); its controller silent for
10 minutes, with **Run the lab from *server*** (the recovery key, an
Owner's username, password, and code, and a tick that the old controller
won't come back); and after taking over.

Decided (2026-12-06 and 07), the maintainer:

1. The page on the server itself, plus `sudo roostack controller promote`.
2. The recovery key opens the server's copy of the lab, and an Owner's
   sign-in is checked against the people in it.
3. The other servers look for the new controller by themselves.
4. Copies hourly when the lab's state has changed.
5. The page is reachable from the home network and, for a cloud server,
   the internet (the recovery key can't be guessed).
6. An old controller that comes back but can't reach its backups (on
   another server's disk) won't notice: an accepted limit, so the page and
   the help ask the Owner to turn it off or wipe it.
