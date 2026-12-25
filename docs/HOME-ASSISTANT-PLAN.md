# Home Assistant (plan, 2026-12-25)

The maintainer chose every recommendation below on 2026-12-25, and stage 1 was built the same day (SPEC §8.6). Stages 2 and 3 aren't built. Mock-ups: [docs/mockups/home-assistant/](mockups/home-assistant/README.md).

## Recommendation

**Run Home Assistant OS in a virtual machine that Roostack sets up, backs up, and gives an address.** Ship guided set-up for a Home Assistant on its own device first, since it's small and people with a Home Assistant Green or a Pi will need it anyway. Don't make an exception to the package policy.

Three reasons:

1. **It's what Home Assistant recommends.** Home Assistant OS is its recommended installation, and 79% of the installations that report themselves use it. The container version has no apps (once called add-ons), which Matter, Thread, and Z-Wave are set up with.
2. **It works, and simply.** On a dev VM it ran under plain QEMU as an ordinary user without privileges, found a device on the home network, and was backed up and restored whole.
3. **It's safer than either container option.** Home Assistant gets its own kernel and its own place on the home network, and can't reach Roostack or other services on the server except through the front door.

The main costs are memory (4 GB set aside, 2 GB at the least), a new kind of service to maintain, and no support for servers on Wi-Fi.

## What Home Assistant needs

From its documentation as of 2026-12-24 ([sources](#sources)):

| | Home Assistant OS | Home Assistant Container |
|---|---|---|
| Supported | Yes, recommended | Yes |
| Apps | Yes | No |
| Updates | From its own pages; the OS falls back to the last version if one doesn't start | Replace the container |
| Finding devices (mDNS, SSDP) | Works on a network of its own | Needs the host's network |
| HomeKit | Works | Needs the host's network, or an mDNS forwarder and settings by hand |
| Matter | An app | A second container, "without support and at your own risk" |
| Thread, Z-Wave | An app | Servers you set up yourself |
| Zigbee (ZHA) | USB | USB |
| Bluetooth | Works | Needs the server's D-Bus and a container run as root; rootless isn't supported |
| Its own backups | Settings, history, apps, and media | Settings and history |

- **Memory and disk:** at least 2 GB and 2 processors for a virtual machine, with 4 GB advised for most homes, and 32 GB of disk.
- **Reverse proxy:** since 2026.8 this is set on its pages, not in a file. It refuses any request with an `X-Forwarded-For` header unless the sender is a trusted proxy. Saving restarts it, and the change is undone unless someone confirms it within 5 minutes.
- **Port:** since 2026.8, Home Assistant OS uses port 80 by default. The container still uses 8123.
- **Updates:** it doesn't update itself today. Installing fix releases automatically is being built, for Home Assistant OS only.
- **Security updates matter.** On 2026-12-11 it released a fix for critical flaws in a library it uses, and its makers turned off their own remote access for older versions until they were updated.

## A correction to the review

The review said host networking is refused so that a compromised service can't reach the rest of the home. **Services can already reach the home:** in a test, a container on a service's network connected to a device on the home network. Roostack's firewall doesn't limit what goes out either (its `output` chain accepts by default), though I tested without that firewall in place.

What the policy does prevent is a service reaching **the server's own loopback**, where Roostack's pages and every other service listen behind Caddy, past the lab's sign-in. That's still a good reason to keep it.

## The options

### 1. Home Assistant OS in a virtual machine

**What the person will do:** choose Home Assistant, choose **On this server**, tick their Zigbee stick, and choose **Set up**. Then create their account in Home Assistant. If the computer's virtualization is turned off, they'll first have to turn it on in its BIOS settings, which is the hardest step for a non-technical person.

**What a technical user will find:** one systemd unit, one disk file, the QEMU command in the journal, and a log on the page.

**Works:** everything Home Assistant OS does, apps included. **Doesn't:** servers on Wi-Fi, cloud servers (no home network, and often no KVM), and processors without virtualization.

| Part | Design |
|---|---|
| Runs | QEMU in a system unit, as a new user, `roostack-vm`, with `NoNewPrivileges`, a read-only system, and QEMU's own system call filter. It isn't the `roostack` user, so someone who broke out of the virtual machine wouldn't get the lab's keys |
| Home network | A macvtap device on the server's network card. The router gives Home Assistant an address of its own, and nothing about the server's own connection changes. It has to let all multicast through (`allmulticast on`), or devices aren't found |
| Address in the lab | A second network card that only the server can use: QEMU listens on a loopback port and passes connections in. Caddy, DNS, certificates, and monitoring see an ordinary port, as for an existing service, and it doesn't matter if the router changes Home Assistant's address |
| Reaching services on the same server | Macvtap stops a virtual machine and its server reaching each other, so Home Assistant couldn't use Frigate or an MQTT broker in Roostack. A small extra network device on the server and one route fix it |
| USB radios | The agent hands one stick, known by its maker, model, and serial number, to `roostack-vm`. QEMU passes it in. Roostack has to notice when it's plugged back in and hand it over again, since QEMU doesn't do it reliably |
| Backups | Each night, Home Assistant holds its database writes, QEMU starts a copy of the disk, and the hold is released. restic backs the copy up, so a restore brings back everything: apps, history, and the radio's network. It needs free space for a second copy of the disk for a few minutes |
| Updates | Home Assistant updates itself from its own pages. QEMU is updated by Debian, and the virtual machine will need a restart to use the new version |
| ARM | Home Assistant publishes an image and Debian has the packages. Not tested |

**Why a cable is needed.** The virtual machine appears on the home network as a second computer sharing the server's network card. A Wi-Fi access point normally accepts traffic only from the device that joined it, so it would reject the virtual machine's. Home Assistant could sit behind the server's own address instead: its pages, cloud integrations, and devices added by address should mostly work, but automatic discovery wouldn't, and HomeKit, Matter, and devices that need to contact Home Assistant would be unreliable or broken. That would seem to work and then fail in confusing ways, so Roostack won't offer it.

**What a backup holds up.** Home Assistant won't be stopped. Home Assistant OS has a mode for backups made from outside: when QEMU's guest agent asks for a freeze, Home Assistant holds its database writes and the system holds all disk writes. Roostack will release both as soon as QEMU has started the copy, which will finish while Home Assistant runs. Some apps ask to be stopped for backups, and those will be down for a few seconds (see [the prototype](#the-prototype)). Home Assistant's own backups are still useful for moving to another device, and can be used alongside.

**Security.** A flaw in Home Assistant reaches the home network, as it does on any device, but not the server. Through QEMU's guest agent, Roostack can run commands as root inside Home Assistant, as it already can in every container. Because Home Assistant is on the home network directly, the lab's sign-in can't cover its address there.

**New root code:** four agent calls, to install the packages from a fixed list, set up or remove the virtual machine's network and unit, and hand over or take back a USB device. The agent will also need to write to `/etc/udev/rules.d`. Everything else goes through QEMU's sockets, without root.

**System packages:** `qemu-system-x86` and `ovmf` (`qemu-system-arm` and `qemu-efi-aarch64` on ARM). That's 29 packages, a 25 MB download, and 130 MB of disk, installed only when someone chooses this. libvirt would make it 101 packages and 191 MB and add a daemon run as root, for things systemd and QEMU already do here.

**Effort:** large. **To maintain:** the unit and its network, the pinned first image, backups of a kind no other service has, and testing against new Home Assistant OS and QEMU versions.

### 2. Home Assistant Container as a package

**What the person will do:** choose **Install**, as for any service. This is the simplest option until they want Matter, Thread, or Z-Wave.

**With the host's network:** it finds devices. But it reached the server's loopback in the test, so it would be behind every other service's sign-in, and Roostack's own pages. That's the app most likely to have many third-party integrations installed. A reviewed exception for one package doesn't change what a flaw in that package can reach.

**With a second address on the home network:** rootless Podman can't make a macvlan on the server's card, because its containers live in a network namespace of their own. Root would have to put the device in at every start, or run Home Assistant in a container as root, which is less isolated than a virtual machine.

**With discovery relayed into the service's network** (an mDNS reflector): keeps the isolation, but it's more root code, needs settings by hand for HomeKit, and wouldn't cover SSDP.

**Works:** Wi-Fi devices, Zigbee by USB, updates and backups like any service, the least memory. **Doesn't:** apps, supported Matter, Bluetooth, and finding devices by DHCP (refused in a rootless container, even on the host's network).

**Effort:** medium. **To maintain:** the exception, and answering why Matter and apps don't work.

### 3. Home Assistant on its own device

**What the person will do:** buy or find a device (a Home Assistant Green was $199 in the latest prices I found), install Home Assistant if it isn't already on it, reserve its address in the router, and add it to the lab with its trusted proxy setting.

**Works:** everything, and the home keeps working while the server is off. **Doesn't:** one mini PC for everything, or backups in Roostack's plan.

**A problem before stage 1:** Roostack's **Check** for existing services didn't send `X-Forwarded-For`, but Caddy does, so Check would say it reached Home Assistant and every visitor would then get "400: Bad Request" until the setting is made.

**Security:** good. It's separate from the server, but keeping it up to date is up to the person.

**Effort:** small. **To maintain:** the steps, when Home Assistant's pages change.

A technical user can also run both as virtual machines on Proxmox, which Home Assistant's installer now sets up. That deserves a paragraph in the help, not a feature.

### Side by side

| | 1. Virtual machine | 2. Container | 3. Own device |
|---|---|---|---|
| Non-technical, one mini PC | **Best**, given 8 GB of memory and a cable | Easy until Matter or apps | Needs a second device |
| Technical user | Good | Good, without apps | Good |
| Matter, Thread, Z-Wave, apps | Yes | No, or by hand | Yes |
| In Roostack's backups | Whole | Yes | No |
| Memory | 2 to 4 GB set aside | Least | None |
| If Home Assistant is taken over | The home network | The home network, and every service on the server | The home network |
| Effort | Large | Medium | Small |

## What was tested

On a throwaway Debian 13 VM (2026-12-24 to 25, QEMU 10.0, Home Assistant OS 18.4, Home Assistant 2026.12.3), with a pretend home network of a router and one device. The VM has been destroyed.

| Question | Result |
|---|---|
| Does it run without root? | Yes, as its own user under a hardened unit. Set up in 9 minutes on a slow connection, most of it downloading |
| Does it find devices? | Not at first. With `allmulticast on`, it offered to pair a test HomeKit lamp by itself, and the network could find `homeassistant.local` |
| Does the second card confuse it? | No. It chose the home network by itself and ignored the other |
| Reverse proxy | Without `X-Forwarded-For`: 200. With it: 400. After trusting `10.0.2.2` (QEMU's address for the server): 200 |
| Memory | QEMU held 4.3 GB for a 4 GB machine. Home Assistant itself was using 0.8 GB, with no apps |
| Backup | Paused for 0.8 seconds. The first took 2.2 GB in restic, and a second a minute or so later 10 MB |
| Restore | 7 seconds, then answering in under a minute, with its account and settings |
| USB | A simulated USB serial device reached it, with its serial number |
| Shutting down | It ignored the virtual power button. Asking through its guest agent took 12 seconds |
| Server and virtual machine reaching each other | Blocked, then both ways with the extra device and route. Tested with network namespaces, not Home Assistant itself |

**Not tested in this first trial:** a real radio, Matter, or Thread; unplugging a radio and plugging it back in; Bluetooth; ARM; Wi-Fi (see "Why a cable is needed"); a 2 GB machine; backups with apps installed, or after weeks of use; Roostack's own firewall alongside it; and whether the extra device could also answer other computers looking for the server, which it mustn't (the kernel's `arp_filter` setting should prevent it).

## The prototype

A second trial, on 2026-12-25, for what the first left open: Home Assistant OS 18.4 in a systemd unit of its own, beside a running Roostack, on a throwaway dev VM (since destroyed). Three apps were running: MariaDB, holding Home Assistant's history; Mosquitto; and Homebox, which asks to be stopped for backups.

| Question | Result |
|---|---|
| Does Roostack's firewall get in the way? | No. The virtual machine reached the server's ports 22, 80, and 443, which any home device can, and not Roostack's own (8480, 8443). Through its second card it reached nothing |
| Do the extra device and route work with the real thing? | Yes, both ways. Another home device asking for the server's address got one answer, from the server's own card, with `arp_filter` on or off |
| What does a backup hold up with apps? | Home Assistant's page answered throughout. History was held for about 4 seconds, then written. Homebox was down for about 6 seconds |
| Does a restore bring the apps back? | Yes. All three ran, MariaDB's tables passed their check, and nothing written before the freeze was missing. It took 34 seconds with 6 GB used, and Home Assistant answered 32 seconds later |
| How big are the backups? | 2.7 GB in restic the first time, then 5 MB a minute later. Each needed 6 GB of free space for the copy |
| Is 2 GB enough? | For this, yes: 1.1 GB was still available with the three apps. A real home, with cameras or many devices, wasn't tried |
| Does it get the right one of two identical sticks? | Yes, when only the chosen one's serial number is given to `roostack-vm` |
| Is the stick back after replugging? | **Not by itself.** If nothing was using it, Home Assistant kept showing one that was gone. Handing it over again fixed it each time |

**What stage 2 has to do because of this:**

- **Start the copy, release the hold, and don't wait for the answer.** Home Assistant answers only once the stopped apps have started again, which took 30 seconds, and once it reported a timeout as an error though all was well. Roostack should ask the guest agent whether the disk is released instead.
- **Watch for the stick being unplugged,** and take it back and hand it over again when it returns.
- **Keep the machine's firmware settings** (`vars.fd`) in the backup beside its disk.

**Still not tested:** a real radio, Matter, Thread, Bluetooth, ARM, a real mini PC, restarting the server, and backups after weeks of use. The sticks were simulated, so replugging a real one may behave differently.

## Stages

1. **Guided set-up for your own device.** Home Assistant appears under **Add a service** with **On a device of its own** and **I already have it**. Check will send `X-Forwarded-For`, recognise Home Assistant, and show the exact address to trust. The help will say how to choose a device and turn on its backups. The website can then say what works.
2. **The virtual machine,** on x86-64 servers with a cable: set-up, address, USB radios, nightly backups, and restore. It shouldn't ship without backups. Built 2026-12-25 (SPEC §8.7; tried on a dev VM, ASSUMPTIONS ES5). It still needs trying on a real mini PC with a real Zigbee stick, but 0.3.0 won't wait for that (the maintainer, 2026-12-25).
3. **Rounding it out:** reaching services on the same server, showing Home Assistant's version and warning when a public one is out of date, moving to another server, and ARM.

## Mock-ups

They cover choosing where (and the same page on Wi-Fi), setting up, what to do once it's ready, its page, making it public, and connecting one on its own device.

One choice in them needs explaining. While Home Assistant is private, Roostack will leave `X-Forwarded-For` out, so it works with nothing to set. Home Assistant will then take everyone for someone at home, which is true while it's private. Before it can be made public, the person will have to turn on the trusted proxy setting, and Roostack will check it. Otherwise, people Home Assistant only lets in at home could sign in from anywhere.

## Stage 2's build (2026-12-25)

How the virtual machine fits into Roostack's code, and where that differs from the options above.

- **A built-in package, `home-assistant`,** like the one behind existing services (SPEC §8.6). It has one storage folder, `machine`, and one web address, so installing, turning off, removing, backing up, restoring, and kept copies are the code every service uses. There's one in a lab at most.
- **A supervisor in the `roostack` user's own systemd,** `roostack-home-assistant-machine.service` (`roostack machine run`, `internal/machine`). It downloads Home Assistant OS (its version and SHA-256 are fixed in Roostack), has the agent install QEMU, asks the agent to start the machine, and shuts Home Assistant down through the guest agent when it's stopped. It also hands USB devices over, and again after they've been unplugged. *Considered:* the agent doing all this, which would put downloads, timers, and QEMU's control socket in the process that runs as root.
- **The machine itself is a system unit,** `roostack-home-assistant.service`, which the agent starts as the user `roostack-vm`, with the sandbox from the prototype. The agent writes QEMU's whole command line: the `roostack` user chooses only the memory, the processors, the network card's address, and the folder, each checked.
- **Four agent calls:** install QEMU and its firmware (two fixed package names), start the machine with its network device, stop it and remove the device, and hand a USB device to `roostack-vm`. That last one changes the device's owner each time it's plugged in, so no udev rule is needed.
- **Files belong to the `roostack` user** and are writable by anyone, in a folder only the `roostack` user can get to (`/srv/roostack` is 0750). The machine's unit sees that one folder and nothing else in `/srv`, and refuses to start if the folder isn't the `roostack` user's. So a restore needs no changes of owner, and a program that broke out of the virtual machine would reach the machine's own files only.
- **Web visitors** go from Caddy to the address's port, then through the same forwarder existing services use, to `127.0.0.1:18123`, which QEMU passes to Home Assistant.
- **Backups:** QEMU writes a copy of the disk as qcow2, so it can go straight back as the disk, without `qemu-utils`. It's made after the guest agent has paused writing for a moment, and deleted once it has been uploaded.
- **Left for stage 3:** Home Assistant reaching services on its own server (the prototype's extra network device), moving it to another server, and ARM.

## Decisions

The maintainer chose the recommendation for all seven on 2026-12-25.

1. **Is the virtual machine the built-in answer?** *Chosen:* yes, with stage 1 first.
2. **May Roostack install QEMU and its firmware when someone chooses this?** *Chosen:* yes, only then, and not libvirt.
3. **Should this be for Home Assistant only, or for any virtual machine?** *Chosen:* Home Assistant only. A general feature would be another product.
4. **Who installs its updates?** *Chosen:* the person, in Home Assistant, until its own automatic updates arrive. Roostack could install them through the guest agent, but would then answer for what breaks.
5. **May it be made public?** *Chosen:* yes, once the trusted proxy setting is made. Its phone app can't get through the lab's sign-in, so that can't be required.
6. **On a roost.ac name, can it be public?** Existing services can't be today, so stage 1 on a roost.ac name will be private, with the lab's VPN for use away from home. *Chosen:* leave that for stage 1, and decide for the virtual machine with Roostack Cloud's own design.
7. **What's the smallest server to offer it on?** *Chosen:* 8 GB of memory, with 4 GB for Home Assistant by default and 2 GB as a choice.

## Whole disk or only the data (2026-12-25)

The maintainer chose to keep backing up the whole disk for now, and to be ready to change it.

- **The alternative:** each night, Roostack has Home Assistant make its own backup (settings, history, and its apps' data) and saves that. A restore sets up a new virtual machine and gives it the backup, and Home Assistant installs its apps again. Moving the files into place ourselves isn't an option: Home Assistant's records of its apps, their versions, and their data have to match.
- **For it:** it's how other services are backed up (their data, not their images), the backups are smaller, and a restore from an off-site backup probably downloads less: about 1.5 GB for a new one, plus its apps and data, against 2 to 3 GB or more for the disk.
- **Against it:** a restore depends on the internet, on the old versions still being available, and on Home Assistant's restore working with nobody there. The whole disk needs none of these from a drive at home (51 seconds, ASSUMPTIONS ES5), and an older backup brings back a system that worked.
- **What will decide it:** in the trial on a real mini PC, how much each night adds over a few weeks, with a Home Assistant update among them, against the size of Home Assistant's own backup. Check too that it can make one unencrypted and uncompressed, or restic would store most of each one again.

## Sources

Home Assistant's documentation: [how it runs](https://www.home-assistant.io/installation/how-home-assistant-runs/), [on Linux](https://www.home-assistant.io/installation/linux/), [HTTP](https://www.home-assistant.io/integrations/http/), [backups](https://www.home-assistant.io/common-tasks/general/backups/), [updating](https://www.home-assistant.io/common-tasks/general/updating/), [Matter](https://www.home-assistant.io/integrations/matter/), [HomeKit](https://www.home-assistant.io/integrations/homekit/), [Bluetooth](https://www.home-assistant.io/integrations/bluetooth/), [Z-Wave](https://www.home-assistant.io/integrations/zwave_js/), [Zeroconf](https://www.home-assistant.io/integrations/zeroconf/) (multicast and macvtap). Also its [December security update](https://www.home-assistant.io/blog/2026/12/11/critical-security-update-in-home-assistant-2026-12-2/), [installation figures](https://analytics.home-assistant.io/), and [work on automatic updates](https://github.com/OpenHomeFoundation/roadmap/issues/168). The Green's price: [LazyAdmin](https://lazyadmin.nl/smart-home/home-assistant-hardware/). Wi-Fi: [Debian's wiki](https://wiki.debian.org/BridgeNetworkConnections).
