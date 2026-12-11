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
  record do not exist there; only the record and shard rules apply. For the
  chunk store on another drive, a directory symbolic link (`mklink /D`) and a
  directory junction (`mklink /J`) are both supported; `bee db nuke` keeps
  either and empties its target. A drive mounted at the sharky folder itself
  is reported by Windows the same way as a junction, so nuke treats it as one;
  that case is not tested. If nuke cannot resolve where such a folder points,
  it stops with an error before removing anything.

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

From the build with [#893](https://github.com/crtahlin/wasp/issues/893),
`bee db nuke` knows about split stores. Stop the node first, as always.

What it does with `localstore/sharky`:

- **A symbolic link** is kept, and the directory it points at is emptied,
  hidden entries such as `.DIRTY` included. The drive's directory stays, with
  its owner and permissions.
- **A mount point**, that is, a directory on another device than `localstore`,
  is kept and emptied the same way. A Btrfs subvolume at that path has its own
  device number, so it is treated as a mount point too.
- **A plain directory** is removed, as before.

**Nuke never empties a directory that holds anything except chunk-store
files.** Before the countdown, and again after it, nuke reads the top level of
the directory it would empty. It empties it only when every entry there is one
of these:

- the chunk store's own files: `shard_NNN`, `free_NNN`, `.DIRTY`, and
  `layout` and `layout.tmp` (written by the planned prefix placement mode);
- operating-system metadata files: `.DS_Store`, `Thumbs.db`, `desktop.ini`;
  these are removed with the chunk store;
- the file system's own directories at a mount root: `lost+found`,
  `System Volume Information`, `$RECYCLE.BIN`; these are left in place.

An empty directory passes. Anything else, for example a `keys` or
`localstore` directory, an `.ssh` directory or any unknown file, makes nuke
refuse, with or without a split record, before it removes anything. The
message lists up to five of the unexpected entries. Check the directory; if it
really is the chunk store and nothing else, empty it by hand with
`find <target> -mindepth 1 -delete`, using the directory the message names,
then run nuke again.

This is stricter than the design in the spec, which says nuke empties the
target. A link pointing at the wrong directory, such as another node's data
directory or a home directory, would otherwise have that directory emptied.
Stock Bee only ever removed the link.

For a mount point at the sharky path, this content rule is the only guard:
the directory nuke empties is the sharky path itself, so there is no location
to compare. Do not weaken the rule.

Mount nothing under the target: a mounted directory there is an entry nuke
does not expect, so nuke refuses.

**Use a subdirectory of the drive, not the root of a volume.** A Windows drive
root such as `D:\` is refused as the root of a file system. A macOS volume
root under `/Volumes` holds `.fseventsd`, `.Spotlight-V100` and `.Trashes`,
which are not on the list, so it is refused too. The recommended layout is a
subdirectory such as `bee-sharky`.

Right before it empties the directory, nuke checks that it is still the same
directory it examined (same file identity) and has not been replaced by a
symbolic link. If it has, nuke stops with an error and removes nothing from
it. It then checks every entry again, all of them first and then each one
right before removing it: a removable entry must still be a regular file and
is removed on its own, never with its contents. On anything else nuke stops at
once, removes nothing more and names the entry.

Nuke removes `indexstore` first, and with it the split record, and empties the
chunk store last. A nuke that stops halfway therefore leaves no record behind;
run it again with the drive mounted and it finishes the job.

`--forget-overlay` and `--forget-stamps` mean what they meant before.

**A link to the wrong place.** Independently of the contents, nuke refuses,
with or without a split record, before the countdown and before removing
anything, when the link resolves to a file instead of a directory, to the
root of the file system, to the data directory or anything inside it (such as
`localstore`, `indexstore` or `keys`), or to a directory that holds the data
directory. It compares file identity, not path spelling, so a second name for
the same directory (other letter case on a case-insensitive file system, a
macOS firmlink, a bind mount, a junction) is caught too. Point the link at a
directory that holds only the chunk store, or remove the link, and run nuke
again.

This refusal applies even without a split record, so it also changes what
nuke does on a node that was never split: a link into the data directory used
to be removed (stock Bee only ever removed the link), and now nuke refuses
and removes nothing.

**A link that points at nothing, on a node without a split record** (for
example an old split node whose drive is missing): nuke keeps the link, logs a
warning naming the directory it could not empty, carries on with the rest and
exits with status 0. When the drive returns, empty that directory before the
next start:

```
find <target> -mindepth 1 -delete
```

Use the directory the warning names, not the link: `find` does not follow a
link given as its starting point, so on the link it deletes nothing.

### When nuke refuses

When `indexstore/.storage-split` exists, nuke checks the chunk store before the
10-second countdown and refuses, removing nothing, unless all three hold:

- the sharky path resolves (it is not a link that points at nothing);
- what it resolves to is not on the device of `indexstore`;
- it holds all 32 `shard_NNN` files.

It repeats the check after the countdown, before it removes anything, because
the drive can be unmounted while it waits. A refusal exits with status 1. The
message names the record file, the sharky path, what it resolves to and the
test that failed, for example:

```
refusing to nuke: indexstore/.storage-split records that the chunk store is on
a separate device, but /var/lib/bee/localstore/sharky (resolved to
/mnt/hdd1/bee-sharky) is a dangling link; mount the chunk-store drive and run
nuke again, or if the drive is gone for good, follow 'If the drive is gone for
good' in the operator documentation (tidy the link or fstab line, delete
indexstore/.storage-split, then nuke)
```

The remedy: mount the drive and run nuke again. If the drive is gone for good,
follow "If the drive is gone for good" above; without the split record the
refusal does not apply.

One case the check does not fully cover: a link to the mount root (not
recommended). If the node was once started without the drive on a build
without the start-up check, or on stock Bee after a rollback, that start wrote
`.DIRTY` and 32 empty shard files into the bare mount point. If that mount
point is not on the device of `indexstore`, a later nuke with the drive
missing passes and empties the bare mount point instead of the drive. The
drive is not touched, so no data is lost, but when it returns it still holds
the old shard files with no index: empty it completely
(`find /mnt/hdd1 -mindepth 1 -delete`) before the next start.

### On builds before this change

Older builds, and stock Bee, remove the link and leave the shard files on the
drive, and on a direct mount can stop halfway. Deleting the files by hand is
not enough: nuke also clears the state store's record of which intervals were
already synced, and without that the node would not pull the history again
(inferred from the code, not tested).
On such a build, nuke a split node as follows. These steps are not tested here.

With the recommended link:

1. Stop the node.
2. Empty the link's target completely:
   `find "$(readlink -f /var/lib/bee/localstore/sharky)" -mindepth 1 -delete`.
3. Run `bee db nuke` with the flags you would use anyway (`--forget-overlay`
   or `--forget-stamps`). It removes the link, `indexstore`, the peer list and
   the state store keys.
4. Recreate the link to the (now empty) target.
5. Start the node.

With a direct mount:

1. Stop the node.
2. Unmount the drive.
3. Run `bee db nuke` with the flags you want. The empty mount point is then an
   ordinary directory and is removed normally.
4. Recreate the mount point directory and mount the drive.
5. Empty it completely:
   `find /var/lib/bee/localstore/sharky -mindepth 1 -delete`.
6. Start the node.
