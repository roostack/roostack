# Make another server the lab controller

One server runs your lab: it keeps the lab's settings and people, serves
Roostack's pages, and is the server the others connect to. Servers calls it
**Runs the lab**. If your lab has more than one server, the Owner can give
that job to another, for example to a new computer that will replace the
old one, or to one somewhere better placed.

The old server stays in the lab as one of its servers, with its services,
until you remove it. Nothing moves between servers except the lab's
settings, people, and records: each service keeps running where it is.

## How

1. On **Servers**, find the server that will take over and choose **Make it
   the lab controller…** on its card.
2. The page checks what it needs:
    - every server can be reached and runs the same release of Roostack;
    - both servers are at home, or both on the internet (handing the lab
      between home and the internet is coming in a later version);
    - no job, such as a backup, is running;
    - the old server's backups can carry on: backups on its own disk become
      a backup store on it, but a drive or another folder has to be swapped
      for another place first, in its backup plan.
3. It says what you'll need to change, if anything. When your public
   services come in through your router's port forward, the router has to
   forward to the new server's address afterwards: tick that you'll change
   it.
4. It says what will stay on the old server: the lab's DNS server and the
   lab's VPN, which your router and devices know by its address. You can
   move them later in **Settings → Home network** and **Settings → VPN**.
5. Enter your password and a code from your authenticator app, and choose
   **Make it the lab controller**.

Roostack's pages will pause for a minute or so while the lab's settings and
people are copied, and public services will be unreachable for a few
seconds while Caddy starts on the new server. The page will then open again
at the same address, served by the new server, and you'll stay signed in.
**Servers** will say what happened for a day afterwards, and remind you of
any router change.

## If the new server doesn't take over

If the new server doesn't answer within five minutes, the old one will run
the lab again by itself, as before, and **Servers** will say why. The other
servers will come back to it once the new one has been silent for ten
minutes, and the new one will drop what it was given and follow the old one
again. Nothing in the lab will have changed.

## Backups and the recovery key

The recovery key goes with the job: the server running the lab is the only
one that has it. The old server will get a backup key of its own, added to
its backups before the switch, so its backups carry on, with the backups
made before still there.

??? info "Technical details"
    The same from the old server's command line, as root:

    ```sh
    sudo roostack controller hand-over <server> -endpoint <address>:51820
    ```

    `-endpoint` is where the other servers will reach the new one (not
    needed for a server the old one connects to), `-dial` is where the new
    one will connect to the old one when only the old one can be reached,
    and `-router-ok` goes ahead although public services come in through
    the router's port forward.

    Every server keeps its own address on Roostack's network; the one
    running the lab also has `100.96.0.1`. Servers follow the controller
    whose certificate has the higher **epoch**, a number that goes up with
    each hand-over, so two servers can never both run the lab. The lab's
    first controller, whose own address is `100.96.0.1`, takes a free one
    when it hands over.
