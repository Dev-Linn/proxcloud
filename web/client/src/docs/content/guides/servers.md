# Working with Servers

Servers are the virtual machines at the center of most projects. This guide covers the compute resources that surround them — key pairs and images — and the day-to-day operations you'll run on a machine once it exists. If you've never launched one, start with [Launch Your First Server](/docs/getting-started/first-server).

Everything here lives under the **Compute** group in the sidebar.

## Launching and sizing

Create a server from **Compute → Servers**. Each machine is a Proxmox VE virtual machine cloned from an **image** (the operating system to boot), sized by a **flavor** (vCPUs, RAM, optional GPU, and a default root-disk size), attached to one of your project's **networks**, given a **key pair** for SSH login (injected by cloud-init), and protected by one or more **security groups**. Pick a flavor that matches the workload, then set the root-disk size; it can't go below what the image needs. The flavor decides which storage the root disk lives on, and the root disk is deleted with the server. ProxCloud places the server on a host where that storage has room for the root disk; if no host has room, or the image can only be cloned on a host where the flavor's storage isn't available, the create is refused with the reason and nothing is created. Try another flavor or ask your operator. Add data disks after launch from **Storage → Volumes** (see [Block Volumes](/docs/guides/volumes)).

To make a server reachable from the internet, attach a public IP on its **Network** tab (see [Public IP](#public-ip) below and [Networking](/docs/guides/networks)).

## Power actions

A server's page exposes the lifecycle controls:

- **Reboot** — asks the guest OS to restart cleanly.
- **Stop / Start** — power the server off and on. A stopped server keeps its disks and network attachments.
- From **More actions**: **Rename**, **Resize** (move to another flavor), **Console** for a browser console, **Hard reboot**, and **Delete**.
- **Hard reboot** resets the server without asking the guest, like a reset button: use it when the guest hangs and **Reboot** does nothing. Data the guest had not written to disk is lost.

There is no console log: Proxmox keeps no record of what a server printed on its serial port, so the product has nothing to show after the fact. Open the console to see what the server prints now.

The **Overview** tab has a panel, **Connect**. It says what applies on your site: the SSH command when the server has a public address; where to attach one when the site offers a public network; and, when the site offers none, that nothing outside your networks can reach the server and how to log in anyway (**Set password**, then the **Serial** console, or SSH from another server on the same network).

The console page has two tabs. **Serial** is a text terminal on the server's serial port, and **Graphical (VNC)** shows its screen. If the server uses its serial port as its display, the page opens on **Serial** and the graphical tab only shows one line saying so.

**Connected** means the serial connection is open, not that the guest has displayed a login prompt. The terminal does not replay earlier output. If you expect a login prompt, click inside the terminal and press **Enter**. If it stays quiet, check **Graphical (VNC)**; not every guest offers a serial login. To move keyboard focus out of the terminal, press **Ctrl+Shift+Space**.

Logging in there needs a password (**More actions → Set password**); a key pair alone is for SSH. When the server is stopped or started again, an open serial session ends: the page says **Disconnected** within about ten seconds and offers **Reconnect**.

Actions the cloud behind your project can't perform are not shown; on Proxmox there is no rescue action. With password login the password is set on the image's default account unless you name a username, which creates that sudo login user instead. The username `root` works too: the server then accepts root's password over SSH, which is exposed to password guessing; a normal user (with sudo) is safer, and the form warns when you pick `root`. The server's **Network** tab lists the addresses the guest reports.

When you're done with a machine, **delete** it so it stops consuming compute and accruing charges. The boot disk goes with the server, and so do all of its backups. Its data volumes are kept, detached and still billed, unless you tick **Also delete this server's volumes** in the delete dialog. Copy off anything you want to keep first.

## Key pairs

SSH access is by key pair, managed under **Compute → Key pairs**. Either upload the public half of a key you already hold, or have the portal generate a pair and download the private key. A generated private key is shown once and cannot be retrieved afterward, so save it the moment it appears.

## Images

**Compute → Images** lists the machine images you can boot from — both the templates the operator publishes and any you own. Choose one when launching a server; the image determines the OS and the default login user.

An image with a desktop is used on the **Graphical (VNC)** tab of the server's console. Its sign-in screen asks for a password, not for a key: create the server with a password, or set one afterwards (**More actions → Set password**). As an estimate, plan 2 vCPUs and 4 GiB of memory for a desktop; Xfce is expected to need about 2 GiB.

To save a server as your own image, open the server's **Images** tab and create an image. ProxCloud clones the server into a template that belongs to your project; it appears under **Compute → Images** and can be used to launch new servers. Deleting the image removes the template.

When your operator has set up an import store, **Import image** on the Images page brings in a public cloud image by URL (qcow2 or VMDK, with cloud-init). Downloading and importing can take minutes; the image then appears in the list.

## Keeping the console in sync

The status you see on a server reflects the real state on the Proxmox VE cluster. It is kept current by a state sample about every minute, a full background sync every 15 minutes, every action you take in ProxCloud, and a live refresh when you open a server. A power change made directly in Proxmox shows within about a minute; other changes appear after the next full sync. For the mechanics, see [How Provisioning Works](/docs/concepts/provisioning).

## User data and metadata

The create wizard takes cloud-init user data (a `#cloud-config` or a script) and any instance metadata the
operator offers. Inside the server, read the metadata with `cloud-init query ds.meta_data.meta`.

## Set password

Sets a user's password in the running server through its guest agent. Without a username it is the image's
default user (`debian`, `ubuntu`, ...).

## Rebuild

Replaces the boot disk with a fresh copy of an image, losing everything on it. The server keeps its addresses,
firewall and data volumes. Delete its snapshots first. The dialog offers the same images as **Create server**: the
public ones and, under **Your images**, the project's own.

## When a host fails

If the host of a server goes down, the server shows **Unknown**. It keeps its addresses and volumes, you are not charged for
the server itself while it lasts, and actions on it are refused until the host is back. It then shows as stopped: start it
again. Other servers in the project are not affected. To have a server restart on another host by itself, enable
**Protection**.

## Protection

The **Protection** tab turns on automatic restart on another host when the server's host fails. On local disks this
keeps a copy of the disks on a second host, with the data as of the last sync (anything written after it is lost),
and the copy is billed per replicated GiB once the first sync is done. On shared storage every host already reaches the
disks, so nothing is copied.

## Backups

When the operator has configured a backup store, the **Backups** tab lists the server's backups. If **Create backup**
is disabled, ask your operator to check backup storage. You can still restore or delete backups listed on the tab.
Restoring a backup replaces the server's disks. **Create backup** asks before it starts: a backup can take minutes, the server
keeps running, and it takes no other action until the backup is done. Backups survive a disk or node failure, but they
are deleted with the server: to keep a server's state beyond that, create an image.

## Snapshots

The **Snapshots** tab saves the state of the server's disks and rolls back to it, losing what was written
since. It protects against mistakes, not against disk or node failure. Local ZFS rolls back to the newest
snapshot only: delete newer ones first. A server with a disk on capacity storage cannot be snapshotted.
Right after a rollback the server is busy for some seconds. Deleting a snapshot then waits for it, up to about half a
minute, before it answers that the server is busy.

On a protected server whose disks are copied to a second host, a snapshot may not be deletable until the next copy is
done. The **Protection** tab shows its state.

**Images** on the same page are something else: a full copy of the server's disk, to create new servers from.

## Public IP

On the server's **Network** tab, attach a public IP from a public network the project may use, then reboot:
the guest brings the address up at boot, and it becomes the default route. Detach gives the address back.

## Servers with several GPUs

A server gets the free GPUs that sit closest together, in the order of their places in the host. If the free ones are on two CPU sockets, the server is created on both, and its page shows which GPUs share a socket, for example "On 2 CPU sockets: GPUs 0-2 | GPU 3". To refuse that, check **Only create the server if all its GPUs share one CPU socket** in the create wizard (`gpuSameSocket: true` in the API, which then answers `409`).

- Set `CUDA_DEVICE_ORDER=PCI_BUS_ID` in the server, so that CUDA numbers the GPUs as the server's page does.
- **Resize** keeps the GPUs. It only goes to a flavor with the same GPU model and count.
- A stopped server keeps its GPUs and is billed for them. Delete it to give them back.
- A rollback or a restore is refused while another server uses a GPU that this one had then. A server whose restore failed keeps its GPUs for the next one, until you delete it.

## Spread groups

Give servers the same spread group in the create wizard to place them on different nodes where possible.
With the strict option, creating one fails rather than share a node. Placement happens once, at create.
