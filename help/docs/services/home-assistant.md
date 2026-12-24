# Home Assistant

[Home Assistant](https://www.home-assistant.io/) controls lights, heating,
sensors, and other devices at home. Roostack doesn't run it, because it
finds devices by listening to your home network, which Roostack's services
can't do. Instead, run Home Assistant on a device of its own, and Roostack
can give it an address such as `https://home.smith.family`, with a
certificate.

Your home will also keep working while your lab's server is off or
restarting.

## Setting it up { #set-up }

1. **Choose a device.** Any of these will do:
    - a **Home Assistant Green**, which comes with everything installed,
    - a **Raspberry Pi 4 or 5**, or
    - a **spare mini PC**.
2. **Connect it to your router with a cable** if you can, since your home
   will depend on it.
3. **Install Home Assistant OS** by following
   [Home Assistant's own steps](https://www.home-assistant.io/installation/).
   A Green needs none. Choose Home Assistant OS rather than the container,
   which doesn't have the apps that Matter, Thread, and Z-Wave are set up
   with.
4. **Open it** at `http://homeassistant.local` from a computer at home (add
   `:8123` if that doesn't answer), and create your account.
5. **Reserve its address** in your router's settings, so that it doesn't
   change.

??? note "If you run Proxmox"

    Home Assistant OS also runs well in a virtual machine on your own
    Proxmox server. To Roostack, it's then a device like any other on your
    home network.

## Backups and updates { #backups }

Roostack **won't back it up or update it**, so set up both in Home
Assistant:

- **Backups:** in **Settings → System → Backups**, turn on automatic
  backups. Choose somewhere off the device to keep them, such as a NAS, and
  save the encryption key it gives you: you'll need it to restore one.
- **Updates:** they show in **Settings**. Install them soon after they come
  out, above all if you've made it public.

## Connecting it to your lab { #connect }

You'll need [a server at home](existing.md#what-youll-need), on the same
network as Home Assistant.

1. On **Services**, choose **Add a service**, then **Set up…** next to
   **Home Assistant**, and then **Connect it**.
2. Type its address on your home network, such as `http://192.168.1.50`. It
   has to be a number, which your router's list of devices will show.
3. Choose **Check**. If Home Assistant is refusing visitors from your lab,
   the page will show the steps below with the address to use.
4. Choose its web address, then **Connect Home Assistant**.

### Telling it to trust your server { #trust }

Home Assistant refuses visitors passed on by a server it hasn't been told
about, with **400: Bad Request**.

1. In Home Assistant, open **Settings → System → Network** and find **HTTP
   server**.
2. Turn on **Trust X-Forwarded-For** and add your server's address on your
   home network to **Trusted proxies**. **Check** will show you which one.
3. Save. Home Assistant will restart.
4. **Open it again within 5 minutes and confirm the settings,** or it will
   undo them.

Reserve your server's address in your router's settings too. If it changes,
or another server starts passing visitors on, add the new address in the
same way.

??? note "Before version 2026.8"

    These settings are in Home Assistant's `configuration.yaml` instead.
    Add this with your server's address, then restart Home Assistant:

    ```yaml
    http:
      use_x_forwarded_for: true
      trusted_proxies:
        - 192.168.1.10
    ```

## Using it away from home { #away }

It starts private: only your home network and [your VPN](../settings/vpn.md)
can reach it. The VPN is the safest way to use it away from home, and the
phone app works over it.

You can [make it public](public.md) instead. Before you do, install its
updates, and turn on two-factor authentication for everyone who uses it, on
their profile page in Home Assistant.

Leave the lab's sign-in off if you use the phone app with this address: the
app can't get through it.

## If it stops answering { #trouble }

See [If it stops answering](existing.md#if-it-stops-answering). If its page
in Roostack says it's **refusing visitors**, it no longer trusts your
server: go through [the steps above](#trust) again.
