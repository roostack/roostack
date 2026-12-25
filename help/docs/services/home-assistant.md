# Home Assistant

[Home Assistant](https://www.home-assistant.io/) controls lights, heating,
sensors, and other devices at home. It finds them by listening to your home
network, which Roostack's services can't do, so it needs a place of its own
there. You can have it:

- [**on one of your servers**](#on-your-server), in a virtual machine that
  Roostack will set up and back up,
- [**on a device of its own**](#a-device-of-its-own), so that your home will
  keep working while your lab's server is off, or
- **wherever you run it already**, by [connecting it to your lab](#connect).

All three can have an address such as `https://home.smith.family`, with a
certificate.

## On one of your servers { #on-your-server }

A virtual machine is a separate computer inside your server. Home Assistant
OS runs in it, so you'll have everything a Home Assistant Green has, its
apps included.

### What the server needs { #what-it-needs }

- **8 GB of memory** or more. Home Assistant will use 4 GB of it, or 2 GB if
  you choose that.
- **At least 10 GB of free disk space.** Home Assistant will start with about
  5 GB, and can grow to 32 GB as its history does.
- **A network cable** to your router. A virtual machine can't join your home
  network over Wi-Fi, because Wi-Fi only lets a computer use one address.
- **An Intel or AMD processor,** with virtualization turned on in the
  server's BIOS settings (often called VT-x, AMD-V, or SVM).
- To be **at home.** A cloud server isn't on your home network.

If a server can't run it, the page will say why.

### Setting it up { #set-up }

1. On **Services**, choose **Add a service**, then **Home Assistant**, and
   **Set it up here**.
2. Choose its memory, its web address, and any
   [USB devices](#usb) to give it.
3. Choose **Set up Home Assistant**. Roostack will download it, which takes
   a few minutes, and its page will show how far it's got.
4. **Create your account as soon as it's ready.** Until you do, anyone on
   your home network could create the first one.

At home, `http://homeassistant.local` works too, even while Roostack isn't
running.

### Zigbee, Z-Wave, and Thread sticks { #usb }

Plug the stick in to the server, then choose **Change** next to **USB
devices** on Home Assistant's page and tick it. Home Assistant will restart.
If you unplug the stick, Home Assistant will get it back when you plug it in
again.

A stick can only be used by one of them at a time, so your server's other
services won't be able to use it.

### Backups { #backups }

Home Assistant will be backed up every night with your other services, and
[restoring it](../backups/restore.md) works in the same way. A backup holds
the whole virtual machine: Home Assistant, its settings and history, and its
apps with their data. It keeps running meanwhile, and only stops writing to
its disk for a moment.

The first backup of a new one is about 2 GB, and later ones only add what
has changed. To keep them small:

- **Keep camera recordings somewhere else,** such as a NAS.
- **Keep only a few of Home Assistant's own backups,** if you turn those on,
  because each one is stored inside the virtual machine and backed up with
  it. They're encrypted, so each takes its full size again.

Turning on Home Assistant's own backups is still worthwhile: they let you
undo an update or a change without restoring everything.

### Updates { #updates }

Roostack won't update Home Assistant. Updates show in Home Assistant, under
**Settings**, so install them soon after they come out, above all if you've
made it public.

### Making it public { #public }

It starts private. Before you can [make it public](public.md), Home
Assistant has to know which visitors come from your lab, or it would take
everyone for someone at home. Choose **Make public…** on its page, and
Roostack will show the steps and check them. They're
[the same as these](#trust), with a different address.

### What doesn't work yet { #not-yet }

- **It can't reach services on the same server,** such as Mosquitto. Home
  Assistant's own apps can do the same work inside it.
- **It can't move to another server.** You can remove it, set it up on the
  other one, and restore one of Home Assistant's own backups there.

## On a device of its own { #a-device-of-its-own }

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

### Backing it up and updating it { #own-backups }

Roostack **won't back it up or update it** on a device of its own, so set up
both in Home Assistant:

- **Backups:** in **Settings → System → Backups**, turn on automatic
  backups. Choose somewhere off the device to keep them, such as a NAS, and
  save the encryption key it gives you: you'll need it to restore one.
- **Updates:** they show in **Settings**. Install them soon after they come
  out, above all if you've made it public.

## Connecting one you run yourself { #connect }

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
