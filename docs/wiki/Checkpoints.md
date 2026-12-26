# Checkpoints

A checkpoint keeps a copy of the files of a project before the agent changes them. With
`/rollback`, you put the files back to the state before a turn. The design follows the
checkpoints of Hermes Agent. Checkpoints are off by default.

## Turn them on

Checkpoints need `git` 2.32 or later on the host. Set this key in `config.yaml` and restart
the gateway:

```yaml
checkpoints:
  enabled: true
```

With checkpoints on and no usable `git`, Tether Agent takes no checkpoint. The gateway log
has one warning, not one line for each take. `tether doctor` shows
`⚠ checkpoints: on, but git 2.32 or later is not installed`.

| Key | Default | Meaning |
|---|---|---|
| `checkpoints.enabled` | `false` | Take checkpoints. |
| `checkpoints.max_snapshots` | `20` | The checkpoints kept for each project. |
| `checkpoints.max_total_size_mb` | `500` | The size limit of the store. |
| `checkpoints.max_file_size_mb` | `10` | A larger file is not stored. |
| `checkpoints.retention_days` | `7` | A project that had no checkpoint for this many days loses its checkpoints. |

## What a checkpoint covers

Tether Agent takes a checkpoint before these tool calls:

- `write_file` and `patch`;
- a `terminal` call with a command such as `rm`, `rmdir`, `cp`, `install`, `mv`, `sed -i`,
  `truncate`, `dd`, `shred`, `git reset`, `git clean`, `git checkout`, `git switch`,
  `git restore`, `git apply`, `git am`, `git stash`, `patch`, `find` with `-delete`, or an
  overwrite with `>`. A form that only checks or lists takes no checkpoint: `git apply` or
  `git am` with `--check`, `--stat`, or `--numstat` and no `--apply`, `git stash list`,
  `git stash show`, and `patch --dry-run`.
  Tether Agent reads the command and tests each part, so a verb inside `bash -c '…'`, `$( … )`, a
  subshell, a pipe, `xargs`, or `sudo` also gives a checkpoint. A command that Tether Agent
  cannot read also gets a checkpoint.
  Such a command with `background: true` also gets a checkpoint. A file that such a command writes
  after the end of the turn counts as changed after the turn. Only **↩️ Restore all** restores
  such a file.

These rules apply:

- A turn takes one checkpoint for each project, before the first change in that project.
- A foreground subagent shares the turn of its parent. A background subagent, a cron run, and
  a goal turn take their own checkpoints.
- A checkpoint with no change since the last checkpoint of the project is skipped.
- At the end of the turn, Tether Agent also keeps an "after" copy of each changed project.
  The safe restore uses it. The copy runs in the background after the final answer. The stop
  of the process waits for it, at most 30 seconds.
- A failed checkpoint never stops the tool call. The log has a warning.

### The project folder

The project of a file is the nearest folder above it with `.git`, `go.mod`, `package.json`,
`pyproject.toml`, `Cargo.toml`, `Makefile`, `pom.xml`, `.hg`, or `Gemfile`. With no such
folder, the project is the folder of the file. For a `terminal` call, the folder comes from
`workdir`, then from the `cd` commands of the main shell before the change, then from the
working folder of the session.

Tether Agent takes no checkpoint of the home folder, `/`, the data dir, the temp folder, or a
protected path.

### What is not stored

- `.git/`, `node_modules/`, `dist/`, `build/`, `target/`, virtual environments, caches,
  binaries, media, and archives;
- `.env*`, `*.log`, `*.pem`, `*.key`, `*.p12`, `*.db`, the SSH keys `id_rsa*`, `id_dsa*`,
  `id_ecdsa*`, and `id_ed25519*`, `.netrc`, `.npmrc`, `.git-credentials`, and `*.tfstate`;
- each folder with a `CACHEDIR.TAG` file;
- a file larger than `checkpoints.max_file_size_mb`.

A project with more than 50,000 files gets no checkpoint. A project with more than 500,000
entries gets no checkpoint too. The count of entries includes the excluded ones. The walk of
the project tree also stops at the 30-second limit of one checkpoint.

## /rollback

1. Send `/rollback`. The reply lists the 10 newest checkpoints of the sessions of this chat
   or topic, with the time, the project, the start of your message, and the count of files.
   The list includes the checkpoints of the cron jobs that this chat made, and of their
   subagents.
2. Tap a number, or send `/rollback <n>` or `/rollback <hash>`. The preview shows the files
   that go back, and each file that changed after the turn.
3. Tap a button:
   - **↩️ Restore <n>** restores only the files that did not change after the turn. A file
     that you or another turn changed later stays as it is.
   - **↩️ Restore all <m>** restores each file of the checkpoint.
   - **❌ Cancel** changes nothing.
4. After a restore, the Telegram reply ends with the line `Undo: /rollback <hash7> all` and the
   button **↩️ Undo this restore**. It puts the files back to the state before the restore.
   The button has no list stamp, so it works after later turns take new checkpoints.

In the CLI, send `/rollback <hash> go` or `/rollback <hash> all`.

The preview names the source of the safe set: "after snapshot", "next checkpoint" (when the
"after" copy is missing), or "file times" (when no later checkpoint exists).

These rules apply:

- A restore is refused while a turn, a background subagent, or a cron agent run is active:
  "A task runs now. Wait for the end, or send /stop in the chat that runs it." In
  `tether chat`, a restore is also refused while a gateway runs on the same data dir.
- A restore does not wait for a background command. The preview lists each background
  command that still runs:

  ```text
  ⚠️ 1 background command still runs and can write during the restore:
  • `npm run watch` (pid 4411)
  ```

  The preview shows 5 commands at most, then `• and N more`. In a chat that is not private to
  you, each line shows only the pid. The reply of a restore has the line
  `⚠️ 1 background command still runs and can write the restored files.` The list has only
  the commands that this process started. After a restart of the gateway, the preview shows
  no list while such a command can still run.
- A restore writes only inside the project folder, and never to a protected path. A file
  that fails the check is not restored, and the reply names it.
- A file in a nested git repository is not restored.
- A restore never deletes a file that the checkpoint did not store. These are a file over
  `checkpoints.max_file_size_mb` at the time of the checkpoint, and a file in a folder that
  was a nested git repository or had a `CACHEDIR.TAG` file. The reply lists such a file
  under "Not restored:". A checkpoint made before this rule has no skip list, so a restore
  of it deletes such a path as before.
- A restore does not touch a file that the "before rollback" point cannot store now. These
  are a file over the size limit now, and a file in a folder with a `.git` or `CACHEDIR.TAG`
  marker now. So the undo can always reverse the restore. The reply lists such a file under
  "Not restored:".
- When a restore refuses each file, the reply has no undo line and no undo button, and the
  restore makes no "before rollback" point.
- A `/rollback` of a checkpoint of another chat, whose folder is gone, gets "No such
  checkpoint. Send /rollback for the list."
- A tap on an old list gets "This list is old. Send /rollback again."
- After a restore, the next message of that session starts with a system note. The note
  names the project, the turn, and the restored files, so the agent knows that the changes
  are gone.
- When you undo a restore and the note of that restore still waits for the next turn, the
  undo removes the note and adds none. When the next turn already read the note, the undo
  adds a note. It says that the restore is gone and that the files are back to the state
  before the restore.

## Prune

- Each project keeps its newest `checkpoints.max_snapshots` checkpoints.
- Once a day, the gateway removes the checkpoints of each project that had no checkpoint for
  `checkpoints.retention_days` days.
- When the store is larger than `checkpoints.max_total_size_mb`, the gateway removes the
  oldest checkpoints. The size prune stops when a removal frees no space. It writes a
  warning to the log, and the next daily prune tries again.
- At the first use of the checkpoints, Tether Agent removes the old temp `index-*` folders in
  `~/.tether/checkpoints/`. A crash leaves them.

## Limits

- A script of `execute_code` that writes a file with its own code is not covered.
- `acp_delegate` is not covered.
- A script file that a `terminal` command runs, for example `python3 x.py` or `make`, is covered
  only when the command also has one of the verbs.
- A word such as `rm` in the text of a command gives a checkpoint also when it is only an
  argument, for example `echo rm -rf x`. The cost is one unused checkpoint.
- A checkpoint before a `terminal` command runs before the approval. A denied command leaves
  one unused checkpoint.

## Security

The store is in `~/.tether/checkpoints/` with mode 0700. The agent tools cannot write it.
The `git` calls of the store get no bound secret, no `GIT_*` variable of the host, no hook,
and no filter of the project. See [Security](Security#protected-paths).
