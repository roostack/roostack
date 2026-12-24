# Bring back hidden backups

Someone who takes over a server, or ransomware on it, may **hide** its
backups at online storage or **overwrite** their files. Backblaze B2, and
buckets that keep old versions, still have what was there before. This page
puts a server's backups back as they were at a time you choose.

It's done by hand, with [rclone](https://rclone.org), on any computer you
trust. If you're not used to a command line, ask someone who is. Do it
soon: the bucket will erase old versions as its own rule says, often after
30 days.

You don't need this for backups on another server's disk, at a friend's lab,
or in Roostack Cloud: a server can't delete or overwrite those.

## First, shut the server out

1. On the server's **Backups** page, open **Manage** on the backup and copy
   the address under **Where it is**, such as
   `s3:https://s3.example.com/my-bucket/roostack/…/…`. After the endpoint
   come the bucket's name and the server's folder.
2. Remove the server from your lab on the **Servers** page, or wipe it, so
   that it can't change anything again.
3. If the **Servers** page says the server still holds the storage account's
   key, give Roostack a new one, then delete the old key with the provider.

## Put the files back

The steps view the bucket twice: `then` is the folder as it was, and `now`
is the folder today. rclone copies back what was hidden or overwritten, and
hides what was added since. On a bucket that keeps versions, nothing is
erased.

1. Make a file called `undo.conf` that only you can read
   (`chmod 600 undo.conf`), with the storage account's key, not a server's.
   `version_at` is a time before the server was taken over, in UTC.

    For Backblaze B2:

    ```ini
    [now]
    type = b2
    account = YOUR-KEY-ID
    key = YOUR-APPLICATION-KEY

    [then]
    type = b2
    account = YOUR-KEY-ID
    key = YOUR-APPLICATION-KEY
    version_at = 2026-10-16T09:00:00Z
    ```

    For other S3 storage (add `region = …` to both if yours needs one):

    ```ini
    [now]
    type = s3
    provider = Other
    endpoint = https://s3.example.com
    access_key_id = YOUR-ACCESS-KEY
    secret_access_key = YOUR-SECRET-KEY
    no_check_bucket = true

    [then]
    type = s3
    provider = Other
    endpoint = https://s3.example.com
    access_key_id = YOUR-ACCESS-KEY
    secret_access_key = YOUR-SECRET-KEY
    no_check_bucket = true
    version_at = 2026-10-16T09:00:00Z
    ```

2. See what would change. This changes nothing:

    ```sh
    rclone --config undo.conf sync --use-server-modtime --exclude "/locks/**" --dry-run \
      then:my-bucket/SERVER-FOLDER now:my-bucket/SERVER-FOLDER
    ```

    Files under `snapshots/` are the backups themselves. If it would delete
    most of the folder, the time or the folder's name is wrong.

3. If that looks right, run it again without `--dry-run`. It downloads and
   uploads each file it puts back, so it can take a while.

If you chose the wrong time, set `version_at` to just before you ran it, and
run it again.

## Check them

With [restic](https://restic.net), your
[recovery key](../start/recovery-key.md) in a file, and the account's key:

```sh
export AWS_ACCESS_KEY_ID=… AWS_SECRET_ACCESS_KEY=…
export RESTIC_REPOSITORY=THE-ADDRESS-YOU-COPIED
export RESTIC_PASSWORD_FILE=recovery-key.txt
restic unlock
restic check
restic snapshots
```

`restic check --read-data` also reads every file back, which is surer and
much slower. If `check` finds no errors and `snapshots` lists your backups, you can
[restore](restore.md) from them. If Roostack then says some
[have odd dates](../trouble/index.md#backups-with-odd-dates), it's because
they've turned up again, and their dates are fine. Delete `undo.conf` and the recovery key's
file afterwards.
