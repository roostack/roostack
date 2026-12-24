# First-run setup

The first time you open Roostack, it will ask a few questions to get your
server ready, which will take about ten minutes. You can leave your lab's
address and the backups for later, but Roostack will remind you until they're
done.

## Before you start

You'll need:

- The **setup code** and the setup page's address. The installer shows
  them when it finishes, and Roostack writes them in its log (*For
  technical users* below says where). The code stops anyone else on your
  network from setting up Roostack before you do.
- An **authenticator app** on your phone, such as Google Authenticator,
  Microsoft Authenticator, or the one in your password manager.
- Nothing, for a free roost.ac address. To use **your own domain**
  instead: the domain and an account with the company that runs its DNS.
  [Your lab's address](../settings/domain.md) explains both.
- If you want to set up backups now: a **USB drive**, a second disk, or an
  online storage account.

## Open the setup page

Open the address the installer showed, such as
`https://192.168.1.20:8443`, in a browser on a computer or phone on the
**same network** as the server. Your browser will warn that the connection
isn't private: compare the certificate's fingerprint with the installer's
first, as [Check the setup page's certificate](install.md#check-the-setup-pages-certificate)
explains, then continue to the page.

You'll do all of setup on this page. Then the
page will close for good and tell you where Roostack is from then on: at
your lab's address if you [gave it one](#5-your-labs-address), otherwise
through SSH. If your lab is linked to Roostack Cloud, the last page will also
offer to send your lab's email [through it](../settings/email.md#through-roostack-cloud).

Once your account exists, the page will ask you to sign in if you come back
to it later, and it will close **24 hours** after your account was made,
finished or not, to keep your server safe. If that happens, continue
through SSH ([Not on the same network?](install.md#not-on-the-same-network)):
setup will continue where you left it.

On a cloud server, or if the page doesn't open, use SSH instead:
[Not on the same network?](install.md#not-on-the-same-network)

## Create your account { #1-create-your-account }

Enter the setup code and choose **Continue**. Roostack will then ask
**What's this server for?**:

A new lab
:   Choose a username, your email address, and a password of at least 12
    characters. Roostack will email you there when the lab needs you, once
    email is set up (see [Email](../settings/email.md)). You can
    also give your lab a name, like "The Smiths' lab". This account is the
    **Owner**: the one person who can change everything. Continue below.

Add it to a lab you already have
:   For a second server: paste a join code from your lab, and this server
    will join it. See [Add a server](../servers/add.md). The rest of this
    page doesn't apply: you manage it from your lab.

Restore a lab from its backups
:   If you're rebuilding a lab you had before (see
    [Restore a whole lab](../trouble/restore-lab.md)).

Nothing is chosen for you, since each is hard to undo.

## Turn on two-factor authentication { #2-turn-on-two-factor-authentication }

Until setup is finished, the page will show only the setup steps, the help,
and **Sign out**.

The Owner can change everything, so Roostack asks for a second proof that
it's you each time you sign in: a six-digit code from your phone.

1. Open your authenticator app and add a new account.
2. Scan the square code on the screen, or type the key shown under it.
3. Enter the six-digit code the app shows.

Keep your phone safe. If you lose it, see
[Locked out](../trouble/locked-out.md).

## Where is this server? { #3-where-is-this-server }

Choose the server's time zone. Roostack uses it for everything it shows and
schedules, such as the nightly backup at 2 am. If your device is in a
different time zone, Roostack will point it out.

Then say whether the server is **at home**, behind a router, or **on the
internet**, like a cloud server (a VPS). Roostack will suggest an answer: a
server with a public address of its own looks like a cloud server. On the
internet, services start public and Roostack's own pages are at
`roost.<your domain>`; [Where your lab is](../settings/domain.md#where-your-lab-is)
explains the difference.

## Who can log in to this server? { #4-who-can-log-in-to-this-server }

This is about **SSH**, a way for someone to log in to the server from
another computer to fix things Roostack can't. Roostack's firewall blocks
everything else apart from your services' web addresses.

Only from my home network *(recommended at home)*
:   From computers at home, or over a VPN. Your lab's other servers can't
    connect, apart from the one that runs the lab, so you can log in to that
    one and then on to a cloud server with this setting.

From anywhere *(recommended on a cloud server)*
:   On a cloud server, this is how you log in. At home, it matters only if
    your router forwards port 22 to this server. Anyone who can reach it can
    try to log in, so use SSH keys, not passwords.

Nobody
:   If something goes wrong that Roostack can't fix, you'll need a keyboard
    and screen plugged into the server.

If you're connected over SSH right now, Roostack will show it and warn you
if your choice would cut that connection.

Then choose **how they log in** (not asked for "Nobody", or on a server
with no SSH server):

With an SSH key only *(recommended)*
:   Passwords will be refused, so nobody can guess one, and nobody can log
    in as `root`: log in as yourself and use `sudo`. Roostack will offer
    this once it has seen someone log in with a key, as an account that can
    use `sudo`, so that turning passwords off can't lock you out. Until
    then, see [Set up an SSH key](#set-up-an-ssh-key).

With a key or a password
:   SSH will work as before. Anyone who can reach it can try to guess a
    password, so Roostack will show a warning on the home page until it's
    keys only.

With "Nobody", it's keys only straight away: nothing can reach SSH, so
there's nobody to lock out, and if you open SSH later passwords are
already off. Change any of this later in **Settings → Remote access**
(for each server).

??? note "For technical users"

    Keys only is one file, `/etc/ssh/sshd_config.d/10-roostack.conf`
    (`PasswordAuthentication no`, `KbdInteractiveAuthentication no`,
    `PermitRootLogin no`), checked with `sshd -t` before SSH reloads (the old file is put back
    if sshd refuses it, and logged-in sessions stay connected). What
    Roostack reports is what sshd really does (`sshd -T`), so a file of
    your own that turns passwords back on shows up too. Debian's
    `sshd_config` reads that folder first and sshd keeps the first value it
    reads, so Roostack's file wins over later ones such as cloud images'
    `50-cloud-init.conf`. A key login counts only if sshd's own `Accepted
    publickey` line says so (`_UID=0`,
    `_EXE=/usr/lib/openssh/sshd-session`), for an account that still exists,
    isn't `root`, and is in the `sudo` group. A `Match` block
    overrides that file for the connections it matches, so Roostack also
    asks `sshd -T -C` about connections from your home network, your other
    servers, and the internet, and from the addresses and users your
    `Match` blocks name; the page names a block that turns passwords back
    on. With socket-activated SSH (`ssh.socket`), Roostack restarts
    `ssh.service` instead of reloading it.

### Set up an SSH key

An SSH key is a pair of files on your own computer: a private key that
never leaves it, and a public key you copy to the server.

Until Roostack has seen a key login, this step and **Settings → Remote
access** have a **Set up an SSH key** button. It opens a guide in four
steps:

1. **Make a key on your computer**, if you don't have one. The guide
   shows how on Windows, macOS, or Linux: `ssh-keygen -t ed25519`, then
   showing or copying the public key (the file ending in `.pub`).
2. **Paste your public key, and choose the account** you'll log in as:
   one the server has already that can use `sudo`, or a new one.
3. **Add it on the server.** The guide puts your key and the account into
   the commands to run as `root` on the server: in the terminal you
   installed Roostack from, or your provider's web console. If you're
   logged in as another account, run `sudo -i` first. Your key isn't sent
   to Roostack: the page only fills it into the commands.
4. **Log in with it once**, with the `ssh` command the guide shows. It
   shouldn't ask for the account's password (it may ask for the key's
   passphrase). Roostack is watching for that login and will tick it off
   by itself.

For an account called `you`, the commands look like this, with your own
key in place of `ssh-ed25519 AAAA… you@laptop`:

```bash
useradd --create-home --groups sudo --shell /bin/bash you
passwd you
mkdir -p -m 700 ~you/.ssh
echo 'ssh-ed25519 AAAA… you@laptop' >> ~you/.ssh/authorized_keys
chown -R you: ~you/.ssh
chmod 600 ~you/.ssh/authorized_keys
```

The first two lines make the account, so leave them out for one the
server has already. `passwd` will ask for the account's password twice.
You'll need it for `sudo`, and for logging in at the server's own screen
or your provider's web console, but SSH won't take it once it's keys
only.

While SSH still takes passwords, you can instead copy the key from your
computer (macOS or Linux) with `ssh-copy-id you@192.168.1.20`, using the
account's name and the server's address.

The account must be able to use `sudo`, since `root` can't log in with
keys only.

??? note "For technical users"

    Roostack doesn't add keys or make accounts itself: `roostack-agent`,
    the part of Roostack that runs as root, has no way to, so nothing
    running as the `roostack` user (a service that's been taken over, say)
    can give itself a way in as root. The page builds the commands in your
    browser, and accepts only one public-key line with no quote, backslash,
    or control character in its comment, since the key goes inside single
    quotes in a root shell. Roostack sees the login in sshd's own log
    (`journalctl _UID=0 _EXE=/usr/lib/openssh/sshd-session`).

## Your lab's address { #5-your-labs-address }

Your services each get their own web address, with a secure (HTTPS)
certificate. Choose one of:

- **A free roost.ac address**: type a name, such as `smiths`, and choose
  **Continue to Roostack Cloud**. Sign up or sign in there and confirm; it
  will bring you back, and setup will continue by itself. Services are at
  `photos.smiths.roost.ac`.
- **Your own domain**, such as `smith.family`: Roostack needs to prove to
  the certificate company that the domain is yours, so it will ask for an
  API token or key for your DNS provider and check that it works before saving it.

Choose **Set this up later** to skip this for now. Your services will still
run, but they can't be reached on the web until your lab has an address.
See [Your lab's address](../settings/domain.md).

## Your backup plan { #6-your-backup-plan }

Choose where your backups go: a USB drive, a second disk, online storage,
or a friend's Roostack. Roostack will list the drives it can see, best
first. [Your backup plan](../backups/index.md) explains the choices.

Choose **Set up backups later** to skip this for now.

## Save your recovery key { #7-save-your-recovery-key }

If you set up backups, Roostack will show your **recovery key**. It's the
only way to open your backups if this server is lost. Write it down or save
it in your password manager, then confirm you have. See
[Your recovery key](recovery-key.md).

## When you finish

Roostack will restart once to use your new settings: this will take a few
seconds, and then the page will open the home page by itself, ready for [your first service](../services/add.md).

??? note "For technical users"

    The setup page, and opening Roostack through SSH, are described in
    [Install Roostack](install.md#not-on-the-same-network).

    **The setup code** is shown when the package finishes installing (run
    `sudo /usr/share/roostack/installed-message` to see it again, with the
    setup page's address and certificate fingerprint), printed in
    the log (`journalctl -u roostack`) and
    saved in `/var/lib/roostack/setup-token` (readable by root and the
    `roostack` user only). It's deleted once the Owner exists.

    **What each step changes:**

    | Step | Where it ends up |
    |---|---|
    | Account | The `users` table in `/var/lib/roostack/roostack.db` (the password as an argon2id hash) |
    | Time zone | The host's time zone, set by `roostack-agent` with `timedatectl` |
    | Remote access | The nftables firewall, applied by `roostack-agent` and saved in `/etc/roostack/firewall.nft`; keys only in `/etc/ssh/sshd_config.d/10-roostack.conf` (at once, not at the restart) |
    | Domain | `/var/lib/roostack/lab.yaml`; the DNS credentials as Podman secrets |
    | Backups | The recovery key in `/var/lib/roostack/backup-key`; where backups go in `/var/lib/roostack/lab.yaml` (`backup:`; each server has its own) |

    The settings you choose, from the time zone to your backups, will take
    effect together at the restart at the end so that you don't watch Roostack restart after every step.
