# Split stores: the index on one drive, the chunk data on another

A wasp node keeps two stores under `<data-dir>/localstore`:

- `indexstore`, the index: small, read and written in small random pieces, so
  it belongs on an SSD.
- `sharky`, the chunk store: the chunk data itself, about ten times the size of
  the index, read and written in 4 KB slots. It can live on a larger and
  cheaper drive, for example a mechanical drive.

wasp has no setting for either path. You place the chunk store on another
drive through the file system, with a symbolic link (recommended) or a mount.
This guide says how, and what wasp does to keep a missing drive from destroying
data. The design and its reasoning are in the
[prefix placement spec](../experiments/prefix-placement/spec.md), section
"Separating the index and chunk stores"; the start-up check described here is
[#892](https://github.com/crtahlin/wasp/issues/892).

The examples use the packaged defaults: data directory `/var/lib/bee`, service
user `bee`, unit `bee.service`. The drive is mounted at `/mnt/hdd1`. Replace
these with your own values.

## How large an SSD

The index is about 9.9 to 12.9% of the chunk store, measured on two bench nodes
with the pebble index engine (449 to 566 bytes of index per chunk). Plan for
about 13% and add headroom. For the prefix placement mode, which is not built
yet, the spec sizes the SSD at about 112 to 114 GB per TB of drive for one node
and at most about 200 GB per TB of chunk storage used. The full table, per drive
size and reserve doubling, and the RAM figures are in "Sizing the SSD and RAM"
in the [spec](../experiments/prefix-placement/spec.md).

Keep the index on the SSD. An index on a mechanical drive makes every lookup a
seek.

## The recommended layout: a link into a subdirectory of the mounted drive

1. Mount the drive at a path of its own, for example `/mnt/hdd1`.
2. Create a subdirectory on it and give it to the node's user:

   ```
   mkdir /mnt/hdd1/bee-sharky
   chown bee:bee /mnt/hdd1/bee-sharky
   chmod 700 /mnt/hdd1/bee-sharky
   ```

3. Make `/var/lib/bee/localstore/sharky` a symbolic link to that subdirectory
   (for an existing node, see "Moving an existing node" below):

   ```
   ln -s /mnt/hdd1/bee-sharky /var/lib/bee/localstore/sharky
   ```

**Link to a subdirectory, never to the mount root.** When the drive is
missing, a link to `/mnt/hdd1/bee-sharky` points at nothing, so nothing can be
written through it. A link to `/mnt/hdd1` itself points at the empty mount
point, which is an ordinary directory on the system drive when the drive is
missing; anything that writes through it then writes to the wrong drive.

Backup and copy tools may copy the link instead of the data behind it. Check
the tool's settings for symbolic links.

### The fstab line

Mount the drive by its file system UUID (`blkid` shows it), not by a device
name such as `/dev/sdb1`, which can change between boots. For XFS:

```
UUID=<uuid-of-the-drive>  /mnt/hdd1  xfs  defaults,noatime,nofail,x-systemd.device-timeout=30s  0  0
```

For ext4, use `ext4` and a last field of `2`, so that `fsck` checks it at boot
(XFS is not checked by `fsck`).

`nofail` with a device timeout keeps a headless server booting, with its SSH
server, when the drive is missing; without it the server would stop in
emergency mode. The node is kept from starting without the drive by the systemd
drop-in below and by the node's own start-up check, not by the boot.

### The systemd drop-in

Make the service depend on the mount. Create
`/etc/systemd/system/bee.service.d/mount.conf`:

```
[Unit]
RequiresMountsFor=/mnt/hdd1/bee-sharky
```

then run `systemctl daemon-reload`. An example ships as
[`packaging/examples/split-store-mount.conf`](../../packaging/examples/split-store-mount.conf).
Do not edit the packaged `bee.service`; a package upgrade replaces it.

What it does and does not do:

- `RequiresMountsFor=` adds `Requires=` and `After=` on the mount unit, so the
  node does not start before the drive is mounted.
- It stops the node only when the mount unit is stopped explicitly, not when
  the mount disappears. `BindsTo=` on the mount unit covers that case, as an
  option.
- Neither catches a failing drive that stays mounted and returns I/O errors.
- A unit whose dependency failed at boot stays failed and does not start by
  itself when the drive appears later. Start it yourself.

**A node whose stores were split before it ran a wasp build with the start-up
check needs this drop-in before the upgrade.** Its split record is written only
by the first start, or the first `bee db` tool run, with both stores present;
until then the check has nothing to protect it with.

One case the check cannot catch: a link to the mount root (not recommended,
see above) on a node with no record yet, whose `indexstore` is on a different
file system from the one holding the bare mount point. If the drive is missing
at that node's first start, the node creates empty shard files in the bare
mount point, sees two devices, and writes a split record for that wrong
layout. This existed before the check; the drop-in prevents it.

## The alternative: mount the drive at the sharky directory

You can mount the drive at `/var/lib/bee/localstore/sharky` itself. The node
then sees an ordinary directory. When the drive is missing, the mount point is
an empty directory on the system drive, so use this layout only together with
the drop-in (with `RequiresMountsFor=/var/lib/bee/localstore/sharky`). A drive
mounted at its root also has ext4's `lost+found`; that is harmless.

## What the node checks at start

The node start and every `bee db` command that opens the chunk store run the
same check, before anything is created under the sharky path.

- **The split record.** The first time either sees `indexstore` and `sharky`
  on different devices, it writes `indexstore/.storage-split` with both device
  numbers (`st_dev`, read with `stat(2)` following symbolic links). The file is
  written through a temporary file, `fsync`, a rename and an `fsync` of the
  directory, so a crash leaves either no record or the whole record. A leftover
  `.storage-split.tmp` is deleted by the next node start or `bee db import`.
  If the record cannot be written, a `bee db` tool logs a warning and carries
  on; a node start logs an error and stops with status 1, so the packaged unit
  restarts it (a full or read-only index drive can be fixed without changing
  the configuration).
- **The start log line.** Every open logs `store devices` with both device
  numbers, the block device each resolves to on Linux (or `unknown`), and
  whether they differ. After a move, check that line names the drives you
  intended.
- **The refusal.** With a split record, the node refuses to start when the
  chunk store is now on the same device as the index, is missing (a link that
  points at nothing), or does not hold every `shard_NNN` file. A refused start
  writes nothing under the sharky path.
- **Device numbers can change between boots.** The check compares the two
  current numbers with each other, not with the stored ones, so a renumbered
  device does not cause a refusal.
- **`st_dev` identifies a mounted file system, not a disk.** Two Btrfs
  subvolumes or two LVM volumes on one disk count as two devices and get a
  split record. A bind mount shares its source's number.
- **Windows.** There are no device numbers, so the device rules and the split
  record do not exist there; only the record and shard rules apply.

A node that never split its stores gets no record and is never refused. It
logs the one extra line at start.

### What the refusal messages mean

A refused node start exits with status 78. The packaged unit has
`RestartPreventExitStatus=78`, so it stops instead of restarting every 5
seconds, and `systemctl status bee` shows it as failed. A `bee db` command
refuses with the same message and exits with status 1.

Status 78 covers the refusals below, including an empty or unparsable record.
A record, a directory or a device number that cannot be read at all (for
example permission denied or an I/O error) is a plain error instead: the node
exits with status 1 and the packaged unit restarts it every 5 seconds until the
cause is fixed. In both cases nothing is created under the sharky path.

- **"the index records that it was on a separate device (split record in
  indexstore/.storage-split), but ... is missing, incomplete or on the index
  device"**: the chunk-store drive is not mounted, is mounted somewhere else,
  is a different drive without the shard files, or the stores were moved onto
  one device. Mount the drive and start the node. If you moved the stores onto
  one device on purpose, see "Clearing the split record". If the drive is gone
  for good, see "If the drive is gone for good".
- **"the index records a prefix store (mode record in
  indexstore/.storage-mode), but ... is missing or incomplete"**: a store made
  by the prefix placement mode lost its chunk store. Restore the sharky
  directory from a backup, or nuke and resync the node.
- **"the mode record in indexstore/.storage-mode and .../layout disagree, or
  the layout file is missing"**: restore the layout file, or if it is lost,
  nuke and resync.
- **"the index is empty but ... holds shard files from an earlier store"**: a
  store left behind, for example by a nuke that did not empty a link target.
  Empty the directory named in the message completely and start again. In the
  default placement mode this is only a warning, and the node starts.
- **"the record file ... cannot be read"**: the record is empty or damaged.
  Delete it if both stores are known to be in place; the next start with both
  stores present writes it again.

## Moving an existing node

These steps are not tested here.

1. Stop the node: `systemctl stop bee`.
2. Create the mount point, mount the new drive there, create the subdirectory
   and give it to the node's user, as in the recommended layout.
3. Copy the contents of `/var/lib/bee/localstore/sharky` into
   `/mnt/hdd1/bee-sharky`, keeping permissions and ownership
   (`rsync -aHAX` or `cp -a`), and compare checksums of the files (for example
   `sha256sum` on both sides).
4. Move the old directory aside, create the link, add the fstab line and the
   drop-in, and run `systemctl daemon-reload`.
5. Start the node and check that the `store devices` line names the intended
   devices. The first start writes the split record.
6. Keep the old copy until the node has run a sample (`/rchash`) and returned a
   result.

## Clearing the split record

To move a split node back onto one device on purpose. These steps are not
tested here.

Wherever a directory is emptied below, empty it completely, hidden entries
such as `.DIRTY` included, with `find <directory> -mindepth 1 -delete`, where
`<directory>` is the real directory, never a symbolic link to it: `find` does
not follow a link given as its starting point, so on the link it deletes
nothing. For a link, use the target it resolves to (`readlink -f <link>`).

With the recommended link:

1. Stop the node.
2. Remove the link `/var/lib/bee/localstore/sharky`, create a new, empty
   directory in its place owned by `bee`, and copy the contents of the link's
   target into it (`rsync -aHAX` or `cp -a`, with checksums compared).
3. Delete `/var/lib/bee/localstore/indexstore/.storage-split` only. A mode
   record, if there is one, stays.
4. Remove the drop-in, and the fstab line if the drive is no longer used.
5. Start the node. Keep the copy on the drive until the node has run a sample.

With a direct mount:

1. Stop the node.
2. Unmount the drive from `/var/lib/bee/localstore/sharky` and mount it
   somewhere else. Check the uncovered mount point for files written while the
   drive was not mounted, and empty it. Then copy the drive's contents into
   it, with checksums compared.
3. Remove the fstab line and the drop-in.
4. Delete `indexstore/.storage-split` only.
5. Start the node. Keep the drive's copy until the node has run a sample.

Until the record is deleted, a start on one device is refused. That is
intended: from the device numbers alone, a deliberate move looks the same as a
drive that failed to mount.

## If the drive is gone for good

The refusal stays as long as the split record does. First tidy up: for a link,
remove the link or point it at an empty directory on a replacement drive; for a
direct mount, remove the fstab line and the empty mount point directory. Then
delete `indexstore/.storage-split`, run `bee db nuke` and let the node resync.

## `bee db nuke` on a split node

`bee db nuke` does not know about split stores yet (planned in
[#893](https://github.com/crtahlin/wasp/issues/893)). With a link it removes the
link and leaves the shard files on the drive; with a direct mount it can stop
halfway. Until that is built, follow "`bee db nuke` on a split node" in the
[spec](../experiments/prefix-placement/spec.md): empty the link's target (or
the drive, after unmounting it) completely, run nuke, then recreate the link
or mount point.
