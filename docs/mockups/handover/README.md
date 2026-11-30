# Handing the controller to another server: the pages (mock-ups, 2026-12-01)

Step 3 of [docs/CONTROLLER-HANDOVER-PLAN.md](../../CONTROLLER-HANDOVER-PLAN.md): the pages for what `sudo roostack controller hand-over` does from the command line, for the maintainer to choose before anything is built.

They reuse the shell of the lab-notes mock-ups (the real sidebar, header, and styles); only what's in each page's middle is mocked, and what's new is outlined with a dashed line. **Open them** through a web server at the repo root, so the real CSS loads:

```sh
python3 -m http.server 8797 --bind 127.0.0.1
```

then <http://127.0.0.1:8797/docs/mockups/handover/servers.html>. The bar at the bottom right switches between the pages, and between light and dark.

The example: the Smiths' lab runs on `nuc` (at home, with Photos, Mealie, and Vaultwarden, public through the router's port forward, Roostack's own DNS server and the lab's VPN on it), and a new `nuc-2025` has joined and runs nothing yet.

## The pages

1. **Servers** (`servers.html`): **Make nuc-2025 run the lab…** on each other server's card, for an Owner only.
2. **Getting ready** (`hand-over.html`), one page, top to bottom:
   - **What will happen**, in four steps, and that the old server will run the lab again by itself if the new one doesn't answer.
   - **Checks**: every server can be reached, every server runs the same release, the new one has room, and whether both are at home or on the internet. A failed check says what to do, and the button waits until they pass.
   - **What you'll need to change**: only when there's something, such as the router's port forward for public services. A tick box confirms it (your choice of 2026-12-01, "say so, then confirm").
   - **What will stay on nuc**: the lab's DNS server and the VPN (your choice of 2026-12-01), and its backups, which keep going with a key of its own.
   - **Confirm it's you**: the password and a two-factor code, as for changing the recovery key.
   - **Technical details**: the same command, the addresses on Roostack's network, and the epochs.
3. **Moving** (`moving.html`): shown from the moment it starts. It's served by the old server while it copies, then by the new one at the same address, so the browser keeps refreshing it and lands on Servers once it's done. The steps are the command line's.
4. **Done** (`done.html`): Servers on the new controller, with a notice that says what happened and repeats any router change left to make. The old server's row says it still runs the DNS server and the VPN.
5. **Didn't finish** (`not-finished.html`): the old server runs the lab again by itself after five minutes without an answer, and says why it came back.

## Questions

1. **The action's name.** "Make nuc-2025 run the lab…" (recommended: it's how the Servers page already describes the role, "Runs the lab"), or "Hand the lab to nuc-2025…", or "Make nuc-2025 the controller…" ("controller" isn't used on the pages today).
2. **Taking the job back by itself** (page 5): after five minutes without an answer, the old server runs the lab again and brings the other servers back (recommended), or it waits for the Owner to choose on the old server's own page?
3. **The notice afterwards** (page 4): until a visitor from outside reaches a public service through the new server, or for a day (recommended), or until the Owner closes it?
4. **Crossing between home and the internet** (step 4, decided "either way"): the getting-ready page would ask the setup wizard's questions there (public pages or tunnels only, the way in). Fine to leave it out of this first version of the pages, and say on the page that it's coming (recommended), since its pages are their own piece?
