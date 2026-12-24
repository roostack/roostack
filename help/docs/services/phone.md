# Use it on your phone

Most services have an app for your phone. Each app will ask where your
service is: type the **address** from the service's page in Roostack, or
from the home page, starting with `https://`. The examples below are for a
lab at `smith.family` that kept the suggested addresses, so yours will
differ.

Your lab needs an [address of its own](../settings/domain.md) first.

## Immich: photos and videos

1. Install the **Immich** app from your phone's app store.
2. Give it your server's address, such as `https://photos.smith.family`.
3. Sign in with your Immich account: the email address and password you
   chose when you installed it, or the one made for you since. If Immich
   uses [single sign-on](single-sign-on.md), you can sign in with your lab's
   account instead.
4. Turn on backup in the app, and choose which albums it should copy.

## Vaultwarden: passwords

Vaultwarden works with the **Bitwarden** apps and browser extensions.

1. You'll need an account first. An administrator can invite you from
   Vaultwarden's **Admin panel**, linked on its page in Roostack, or turn on
   **Allow anyone to create an account** in its [settings](settings.md) while
   you make yours.
2. Install **Bitwarden** from your phone's app store.
3. Before you sign in, choose to use your own server (the app calls it
   **self-hosted**) and give it the address, such as
   `https://vault.smith.family`.
4. Sign in with your email address and master password.

## Jellyfin: films, TV, and music

1. Install a **Jellyfin** app on your phone or TV.
2. Give it the address, such as `https://jellyfin.smith.family`.
3. Sign in with a Jellyfin username and password. The administrator you made
   at install can add more people in Jellyfin's **Dashboard**.

## Calendars and contacts (Radicale)

Your calendar and contacts apps can sync with Radicale using two common
standards, called CalDAV (calendars) and CardDAV (contacts).

1. You'll need a Radicale account: the one you made at install, or one added
   with **Add a person or change a password** on the service's page.
2. On an iPhone, iPad, or Mac, add a CalDAV account and a CardDAV account in
   the device's settings. On Android, you may need an app that syncs CalDAV
   and CardDAV.
3. For the server, give the address, such as `https://dav.smith.family`, with
   your Radicale username and password.

## Away from home

At home, a service starts private, so your phone will only reach it on your
home network. To use it anywhere else, either:

- turn on the [lab's VPN](../settings/vpn.md) and add your phone to it, which
  keeps the service private; or
- [make the service public](public.md), so that it opens without a VPN.
  Anyone on the internet will then be able to reach its sign-in page, so use a
  strong password. Calendar apps have no sign-in page for Roostack to protect,
  and it will ask you to confirm before making Radicale public.
