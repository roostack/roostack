# When a server is gone

If one of your lab's servers stops working for good (a dead disk, a
stolen laptop, a cloud server you stopped paying for), Roostack can
restore its services onto another server from their backups.

!!! tip "Switched off isn't gone"

    A server that's only switched off, or whose network is down, will come
    back by itself when it's running again, with its services. Wait for it
    if you can.

## Restoring its services

1. Go to **Servers**. A server that can't be reached says
   **Not connected**.
2. Choose ***server* is gone: restore its services…**
3. Tick the services to restore now. Each one says which backup it comes
   from (the newest that can still be read, which is at another of its
   backup places if the server's own drive can't be reached either) and how big it is. All are ticked when they
   fit on the server you restore onto.
4. Choose which server to restore them onto, tick ***server* isn't coming back**,
   and choose **Continue**.

The services will be restored one after another, and the page will show how
it's going. A service with no backup that can be read can't be restored:
remove it from its page, and install it again if you need it.

## Services waiting to be restored

The services you didn't tick **will wait to be restored**. They won't run
anywhere, but nothing will be deleted:

- The **Services** page and the home page say they're waiting.
- Restore one whenever you like, onto any server (one you add later
  included): **Backups → Restoring**, or **Restore…** on its page.
- Their backups will be kept: the nightly clean-up never removes the last
  backups of a service that's no longer backed up.
- Don't need one any more? **Remove *service* and delete its backups…** on
  its page will delete it, and every backup of it, for good.

Once none of its services are waiting, the gone server will leave the lab.
Its own backups will stay where they are.

??? note "For technical users"

    Saying a server is gone marks each of its services `waiting: true` in
    its instance file (`/var/lib/roostack/services/<service>.yaml`), with
    `host` still naming the gone server, so it's in no server's assignment.
    Restoring uses the restore through the controller (see
    [Get something back](../backups/restore.md)): the controller streams
    the service's snapshot from whichever repository it reads, with the
    secrets saved in it, to the new server. "Remove and delete its backups"
    runs `restic forget --prune` on every snapshot tagged
    `service=<name>`, in every repository the recovery key opens.

## When the server that runs the lab is gone

The lab's controller, the server that runs Roostack's pages and keeps the
lab's settings and people, can be gone for good too. Every other server
keeps a copy of the lab for this, sealed with your recovery key, so you
can run the lab from one of them instead:

1. Check the controller first: whether it's switched on, its network
   cable is in, and the router is up. A server that's only switched off
   or offline will reconnect by itself once it's on again, and nothing
   will be lost by waiting.
2. If it's gone for good, open another server's own page at
   `https://<its address>:8443`, from your home network (or from
   anywhere, for a cloud server). Your browser will warn about its
   certificate once, as it did during setup. After the controller has
   been silent for 10 minutes, the page will offer to run the lab from
   that server: choose **Run the lab from *server* instead…**.
3. It lists what taking over will mean, which can't be undone: changes
   made after its copy of the lab will be lost, the old controller's
   services will stay down until you restore them, and the old
   controller must stay off. Enter the lab's **recovery key**, an
   Owner's username, password, and code, tick that the old controller
   won't come back, and choose **Run the lab from *server* instead of
   *controller***.

That server will run the lab a minute later, and the other servers will
find it by themselves within about 20 minutes. If visitors come in through
your router's port forward, change it to forward ports 443 and 80 to the
new server: until then, your public services and Roostack's pages from
outside won't be reachable.
Sign in with the same username, password, and code. Then restore the
services that ran on the old controller onto another server, as above.

If the old controller comes back, turn it off or wipe it: it may not
notice that another server has taken over, and two servers must never
both run the lab.

??? info "Technical details"
    Every hour the controller sends each server its state (settings,
    people, the lab's certificate authority, and secrets), sealed with the
    recovery key, which only the controller keeps. Taking over opens it,
    checks the sign-in against the people in it, and makes the server the
    controller in the next epoch. A server that hasn't heard from its
    controller for 10 minutes tries each of the lab's other servers, and
    follows only one whose certificate the lab's authority signed for a
    newer epoch. The new controller also marks the old one's backups, so
    that it stands down at its next backup if it can reach them. History
    says who took over, or that it was done on the command line.

### If nobody can sign in { #nobody-can-sign-in }

On the server's command line, the recovery key alone is enough, such as
after a fire that took an Owner's phone too, or when you're helping a family
that has only the printed key. Open a terminal on the server you want to run
the lab from, with a keyboard and screen or over SSH, and run:

```bash
sudo roostack controller promote
```

Once that server runs the lab, the command will list the lab's Owners and
how to reset their password and two-factor, so that you can sign in as one
of them.
