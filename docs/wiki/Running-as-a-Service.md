# Running as a Service

This page shows how to keep Tether Agent on all the time, and how to update it, back it up,
and restore it. It applies mostly to Linux with systemd, for example a small VPS.

## The gateway

Tether Agent has two roles in one binary:

| Role | Command | What it runs |
|---|---|---|
| Chat | `tether chat` | One chat in the terminal. It stops when you quit. |
| Gateway | `tether gateway` | The Telegram channel, the cron scheduler, and the dashboard (when it is on). It runs until you stop it. |

Only the gateway polls Telegram, runs cron jobs, serves the dashboard, and runs background `delegate_task` batches.
A `tether chat` can run next to the gateway. Both use the same `state.db`.

Only one gateway can run for each data dir. The gateway holds a lock on `gateway.lock` and
writes its process id into the file. A second gateway stops with this error:

```text
another gateway is running (pid N); stop it first or use tether chat
```

The operating system releases the lock when the process ends, so a crash does not leave a
stale lock.

If Telegram is not set up, the gateway runs only cron. Cron jobs then cannot send their
results to a chat.

## Set up the systemd unit

The setup wizard writes the unit file for you. Run `tether setup` and answer yes at
`Write the systemd unit?`. The wizard keeps your other settings. If a unit file exists, the
wizard copies it to a `.bak` file first.

There are two kinds of unit:

| Kind | Command | Unit file | When to use |
|---|---|---|---|
| User unit | `tether setup` | `~/.config/systemd/user/tether.service` | The normal case. No root is necessary. |
| System unit | `sudo tether setup --system` | `/etc/systemd/system/tether.service` | You want a system service. The unit gets a `User=` line with your user name. |

`tether setup` refuses a unit that would run the gateway as root. This applies to these cases:

- You run `tether setup` as root. The user manager of root runs the unit.
- You run `tether setup --system` as root, but not through `sudo`.

The command prints `setup: the unit would run the gateway as root. Run setup as your user (with
sudo for --system), or add --allow-root to run the gateway as root.` The wizard checks this before
the first question. Add `--allow-root` to write the unit anyway. When the gateway runs as root, it
prints a warning at the start: `gateway runs as root: each command of the agent runs as root too.`
`tether doctor` has the check `gateway user`. It reads the installed unit. It warns when the unit
runs the gateway as root, and it shows `run tether setup --system with sudo from your user account`.

With `--system` under `sudo`, the wizard uses the data dir of the user who called `sudo`, for
example `/home/you/.tether`. A `--data-dir` flag or `TETHER_HOME` wins over this rule. After
the wizard, that user owns the data dir and its files, because the system unit runs as that
user. If the change of the owner fails, the wizard prints the command to run, for example:

```text
setup: cannot give /home/you/.tether to you: <cause>. Run: sudo chown -R you: /home/you/.tether
```

The unit runs `<binary> gateway --data-dir <dir> --log-stderr`. `<binary>` is the path of the
`tether` binary that ran the wizard. The unit also contains these settings:

| Line | Purpose |
|---|---|
| `ExecReload=/bin/kill -USR1 $MAINPID` | `systemctl reload tether` restarts the gateway after the running turns. |
| `Restart=on-failure`, `RestartSec=5` | systemd starts the gateway again 5 seconds after a crash. |
| `StartLimitIntervalSec=240`, `StartLimitBurst=10` | In the `[Unit]` section. systemd stops after 10 starts in 240 seconds, and the unit is `failed`. |
| `ExecStartPre=-/bin/sh -c '<script>' tether-guard <binary> <data dir>` (3 lines) | The rollback guard. It counts the starts of a new version on probation, and at the 4th start it puts the previous binary back. In a system unit, only the second line uses the prefix `-+`, because the binary folder can belong to root. See [The rollback guard](#the-rollback-guard). |
| `LimitCORE=0` | A crash writes no core dump, so a secret cannot go to the disk in a dump. |
| `RestartForceExitStatus=75`, `SuccessExitStatus=75` | A `/restart` ends with exit code 75. systemd starts the gateway again and does not log a failure. |
| `TimeoutStopSec=<n>` | The larger of 60 and `agent.restart_drain_timeout_s`, plus 30 seconds. The default is 210. |
| `KillMode=mixed` | systemd sends `SIGTERM` only to the gateway, so the tool commands can finish during the drain. |
| `OOMPolicy=continue` | When the server has no free memory, the kernel can stop one command. The gateway then continues. With the default of systemd, the whole service stops. |
| `Environment=TZ=<zone>` | The time zone of the cron schedules. |

`docs/tether.service` in the repository is an example of this unit.

After the wizard writes the unit, it shows the path and the commands that start the service.

> **Note:** the wizard only writes the file. It does not run `systemctl`.

> **Caution:** keep the API keys of the service in `~/.tether/.env`. The service does not get
> the variables of your shell. `tether doctor` in your shell can pass with a key from the
> shell, but the service then has no key.

### Start a user unit

1. Load the new unit:

   ```sh
   systemctl --user daemon-reload
   ```

2. Start the gateway now and at each boot:

   ```sh
   systemctl --user enable --now tether
   ```

3. Keep the user services on after you log out:

   ```sh
   loginctl enable-linger $USER
   ```

4. Look at the log:

   ```sh
   journalctl --user -u tether -f
   ```

For a system unit, use the same commands without `--user`, with `sudo`, and without the
`loginctl` step.

### The time zone of cron jobs

Cron schedules use the time zone of the gateway process. The wizard writes it into the unit
as `Environment=TZ=<zone>`. The wizard finds the zone in this order:

1. The `TZ` environment variable.
2. `/etc/timezone`.
3. The target of the `/etc/localtime` link.
4. `UTC`.

To change the zone, edit the `Environment=TZ=` line, then run `systemctl --user daemon-reload`
and `systemctl --user restart tether`.

### A unit from an older release

The stop and restart settings of the unit changed in v0.7.0. If you used an older release,
run `tether setup` again and answer yes at `Write the systemd unit?`. `tether doctor` and the
gateway log give a warning when the unit is old.

A unit from a release before the rollback guard has no `ExecStartPre` line and no
`StartLimitBurst` line. `tether doctor` and the gateway log then show: "The unit has no
rollback guard (ExecStartPre and StartLimitBurst), so a release that cannot start restarts
forever." Run `tether setup` again and answer yes at `Write the systemd unit?`.

A unit with the first form of the guard has one `tether-guard` line. `tether doctor` and the
gateway log then show: "The unit has an old rollback guard. In a system unit, the old guard
writes in the data folder as root." Write the unit again with the same steps.

A unit can also have the old memory policy or the old start limit. `tether doctor`, `/doctor`,
and the gateway log then show one or both of these sentences:

- "The unit has no OOMPolicy=continue, so systemd stops the gateway when the kernel stops one
  command for memory."
- "The unit has StartLimitBurst=5, so some restarts before a bad update can stop the automatic
  rollback."

Write the unit again with the same steps, because `tether update` does not change the unit. The
check reads only the unit file. When you set `OOMPolicy=continue` in a drop-in file, the first
sentence stays until you write the unit again.

## Stop and restart

When the gateway stops, it tries to finish the running replies first. It does these steps:

1. It stops reading new messages.
2. It sends a notice to each chat with a running reply, for example:
   `⚠️ The gateway is restarting. I will try to finish this reply first, for up to 3 min.`
3. It waits for the running turns to end, and for the messages that it still prepares, for
   example a voice note in speech to text. It waits for at most
   `agent.restart_drain_timeout_s` seconds. The default is 180.
4. It saves the messages that still wait in the queue, and it cancels the rest of the work.
   A message that it could not prepare in time, or that comes after the drain, gets this
   reply: `⚠️ Tether Agent stopped before it could read this message. Send it again.`

An open dashboard page keeps its event stream until the drain ends, so it shows the end of the running turn. Then the stream closes. The page reconnects by itself: after 1 s, then with a back-off up to 10 s. It loads the saved messages again, so it shows each answer one time.

On the next start, the gateway continues each reply that it cut, if the cut is recent
(`agent.resume_freshness_s`, default 3600 seconds; `0` turns this off). It never runs an old
tool call again. Photos and files in a waiting message are lost, and the agent gets a note
about the loss. After 3 resumes in a row, the gateway stops the automatic resume and tells
you. After a restart, a continued reply, a waiting message, a goal turn, and a batch result
send their notices as separate messages, for example the compaction notice and the tool-round
limit notice.

A [wait for a usage limit](Commands#the-wait-for-a-usage-limit) of a chat is in `state.db`, so a
restart does not lose it. A continuation that the stop cut runs again, and
`agent.resume_freshness_s` does not apply to a wait. When the planned time passed more than 24
hours ago, the chat asks you first. With `agent.limit_wait_max_s: 0`, the next start ends all
waits, pauses each goal that waits, and sends one line to each chat. Send `/wait` in a chat to
see its wait.

An active goal continues when the gateway was down for less than `agent.resume_freshness_s`.
Else it pauses, and the chat gets a notice with Resume and Clear buttons.

There are three ways to restart the gateway:

| Method | Command |
|---|---|
| From a chat | Send `/restart`. The gateway restarts after the running turns end. |
| With systemd | `systemctl --user reload tether` (sends `SIGUSR1`), or `systemctl --user restart tether`. |
| With a signal | `kill -USR1 <pid>` |
| From the dashboard | Restart the gateway on the System operations page, or send `/restart` in the chat. The page shows "Restarting…" until it reconnects. |

Under systemd, a restart from `/restart` or `SIGUSR1` ends the process with exit code 75, and
systemd starts it again. Without systemd, the process starts itself again in place.

After a `/restart`, the chat that sent it gets a message that the session continues. After an
update to a new version, the home chat gets a message with the old and the new version. After a
rollback, it gets the rollback message. See [The rollback guard](#the-rollback-guard). When
`approvals.chat_mode` is `auto`, your private chat gets one message about the approval modes,
one time for each install. An install that got this message from an older version gets the
message "🧭 **Full mode is now auto mode**" one time. The mode line of `tether chat` does not
stop these messages. See
[Security](Security#modes-for-a-chat-or-a-topic).

`SIGINT` and `SIGTERM` stop the gateway with the same drain steps.

A coding task of `acp_delegate` often takes longer than the drain. The reply to `/restart` names
each running coding task, for example:

`A coding task of claude-code runs. It stops if it does not end in 3 min.`

After the drain, the gateway cancels the task and stops the coding agent. The files that the
coding agent changed stay. The next `acp_delegate` call in the same session continues the
context of the coding agent.

## Update

`tether update` replaces the binary with the latest release.

```sh
tether update            # install the latest release
tether update --check    # only show if a newer release exists
tether update --tag v1.2.3   # install a specific release
tether update --rollback     # put the previous binary back
```

The command does these steps:

1. It gets the release data from GitHub.
2. It downloads `checksums.txt` and the archive for your platform.
3. It checks the SHA-256 sum of the archive.
4. It extracts the new binary and runs `<new binary> version` as a test.
5. It keeps the old binary as `<binary>.prev`. It makes a hard link, or a copy when the file
   system has no hard links.
6. It replaces the old binary in one atomic rename. It follows a symlink to the real file.
7. It writes `<data dir>/update/probation.json` with the old and the new version.

The command checks that it can write the binary before the download. A binary in a system
folder, for example `/usr/local/bin`, needs `sudo tether update`. With `sudo`, the command
finds the gateway of the user who ran `sudo`. It also reads the `update` keys from the
`config.yaml` of that user. When the file does not load, the command prints a warning and uses
the default time limits.

When a gateway runs, the new binary is not active until the gateway restarts:

- In a terminal, the command asks
  `Restart the gateway now? The running turns get time to end first.` If you answer yes, it
  runs `systemctl --user restart tether` for a user unit.
- For a system unit, it runs `systemctl restart tether` only when it runs as root
  (`sudo tether update`). Else it prints `sudo systemctl restart tether`.
- Under `sudo` with a user unit, it does not ask. It prints the restart command for your user.
- With no unit file, it tells you to stop the gateway and start it again.
- Without a terminal, it prints the restart command.
- `--restart` and `--no-restart` give the answer before the question.

The restart after an update uses the same drain. A running coding task stops when the drain
ends. Wait for the task to end before you restart, if you want its result.

> **Note:** if the agent runs `tether update` from inside the gateway, the command cannot
> restart the gateway. Send `/restart` in the chat after the update.

### The rollback guard

A new version is on probation until the gateway answers its first turn, runs for 120
seconds, or stops cleanly. The systemd unit counts the starts of a version on probation.
These rules apply:

1. After 3 failed starts, the 4th start puts `<binary>.prev` back. It keeps the failed
   binary as `<binary>.failed`.
2. The gateway adds the failed version to the skip list `<data dir>/update/skipped.json`.
   The home chat gets the rollback message.
3. `tether update` and `tether update --check` skip a version on the list. They print
   "<version> was rolled back. Run tether update --tag <version> to install it."
4. `tether update --tag <version>` installs a skipped version and removes it from the list.
5. When the previous binary also fails, systemd stops after 10 starts in 240 seconds.

The guard has three `ExecStartPre` lines. Each line runs a fixed `sh` script before the
gateway starts:

1. The first line counts the starts in `<data dir>/update/probation.count`. At the 4th
   start, when `<binary>.prev` exists, it renames `probation.json` to `probation.swap`.
2. The second line puts `<binary>.prev` back when `probation.swap` exists. It renames only
   `<binary>`, `<binary>.prev`, and `<binary>.failed`. It does nothing when one of these
   paths is a symlink or a folder.
3. The third line ends the swap. When the swap is done, it renames `probation.swap` to
   `rolled-back.json`. When the swap failed, it renames `probation.swap` back to
   `probation.json`, and the next start tries the swap again.

In a system unit, only the second line runs as root (`-+`), because the binary folder can
belong to root. It only tests for `probation.swap`. It never writes in the data dir, because
the service user owns the data dir. The first and the third line run as the service user.

The automatic swap needs write access to the binary folder:

- A user unit runs all three lines as your user. Keep the binary in a folder that your user
  can write, for example `~/.local/bin`. With a binary in a folder of root, for example
  `/usr/local/bin`, the swap fails, and the failed release starts again.
- A system unit swaps the binary as root. Keep the binary in a folder that only root can
  write.

A network fault is not a failed start. When the gateway cannot reach Telegram at the start,
it tries again after 2 seconds, then after double the time, up to 60 seconds, with no end.
It stops only when Telegram refuses the bot token.

Each start counts toward the limit of 10 starts in 240 seconds: a crash, a `/restart`,
`systemctl reload tether`, and `systemctl restart tether`. After the limit, systemd does not
start the gateway, and the unit is `failed`. To start it again, do these steps:

1. Clear the failed state:

   ```sh
   systemctl --user reset-failed tether
   ```

   For a system unit, run `sudo systemctl reset-failed tether`.

2. Start the gateway:

   ```sh
   systemctl --user start tether
   ```

   For a system unit, run `sudo systemctl start tether`.

To roll back by hand, run `tether update --rollback`. It puts `<binary>.prev` back, keeps
the current binary as `<binary>.failed`, and adds the current version to the skip list.
Then it restarts the gateway like an update. With no `<binary>.prev`, it stops with "No
previous binary at <path>. Run tether update --tag <version> to install an older release."

The guard has these limits:

- The first update into this release has no guard. The old binary runs that update, so it
  writes no `.prev` file and no probation file.
- After a rollback to a release that is older than the guard, the chat gets no rollback
  message. The old binary does not read the rollback file.
- After a rollback to an older binary, `tether restore` of that binary refuses a backup
  from a newer binary with the "schema too new" error.
- A binary from before the mode `auto` does not start with `approvals.chat_mode: auto` in
  `config.yaml`. Write `full` in the file while a rollback to such a binary is possible, or
  remove the key. Such a binary reads a stored `auto` mode of a chat as `guarded`, so it asks
  more questions and is not less safe.

On macOS there is no service step. Stop the gateway and start it again after the update. The update also keeps `<binary>.prev`, and `tether update --rollback` works, but no start counts.

## Back up

`tether backup` writes one `.tar.gz` archive. It can run while the gateway runs.

```sh
tether backup                   # writes ~/.tether/backups/tether-backup-<date>-<time>.tar.gz
tether backup --out /path/file.tar.gz
tether backup --out - | ssh nas 'cat > tether.tar.gz'
```

The archive contains these items:

- `state.db` (a consistent copy, made with SQLite `VACUUM INTO`)
- `config.yaml`
- `memory/memory.md`, `memory/user_profile.md`, `memory/rules.md`, and the memory notes in `memory/notes/`
- `skills/` (with the skill copies in `skills/.history/` and the archived skills in `skills/.archive/`)
- `scripts/`

The archive never contains `.env`. A literal secret in `config.yaml` becomes a `${NAME}`
reference, and the known secret values are masked in the database copy and in the text files.
The mask covers a secret value of 8 or more characters. `tether backup` names each shorter
secret in a warning, for example
`Warning: 1 secret is shorter than 8 characters and is not masked: SMTP_PIN.` Make such a
secret longer, or keep the archive in a safe place. The backup does not mask an encoded form
of a secret, for example base64.
The archive still holds your messages, so keep it private.

To make a backup each night, add this line to your crontab (`crontab -e`). Cron does not read
your shell `PATH`, so give the full path of the binary:

```sh
0 3 * * * $HOME/.local/bin/tether backup
```

Each backup is a new file. Delete the old archives in `backups/` from time to time.

### Automatic snapshots

Tether Agent also copies `state.db` by itself into `<data dir>/snapshots/`:

- `pre-<NNN>-<YYYYMMDD-HHMMSS>.db` before a migration of the database schema. `<NNN>` is
  the first new migration. A new, empty database gets no copy.
- `weekly-<YYYYMMDD>.db` each week. The gateway makes it when no turn runs.

It keeps the 2 newest copies of each kind. It removes a `pre-` copy after 30 days, but it
always keeps the newest one. Each copy has mode 0600, and the folder has mode 0700. It
checks each copy with `PRAGMA quick_check` and removes a bad copy. `tether backup` does
not include `snapshots/`. `tether doctor` shows the count, the age of the newest copy, and
the size.

## Restore

Stop the gateway and quit every `tether chat` before a restore. The restore refuses to run
while a gateway holds the lock or a chat has the database open.

```sh
systemctl --user stop tether
tether restore ~/.tether/backups/tether-backup-<date>-<time>.tar.gz
```

The restore does these steps:

1. It checks the full archive before it changes anything. It refuses a file that is not in the
   allowed list, and it refuses an archive from a newer database schema.
2. It asks you to type `restore` to continue. `--yes` skips the question. A restore from stdin
   (`-`) or without a terminal needs `--yes`.
3. It moves the current data to `pre-restore-<time>/` in the data dir.
4. It puts the data from the archive in place.
5. It lists the variables that `.env` must contain. The list has each `${NAME}` in
   `config.yaml`. It also has the key variable of each preset entry with no `api_key`, for
   example `OPENROUTER_API_KEY`. If a variable is missing, the list starts with
   `config.yaml needs these variables in .env:`.
6. It scans the restored skills with the skill guard. When a skill has dangerous content and no
   owner override, or the guard cannot scan it, it prints
   `Warning: <n> skills have content that the guard rates dangerous, with no owner override: <list>. Read the files, or remove the skill.`
   The rule of a skill that the guard cannot scan is `cannot scan: <reason>`. The restore does
   not remove the skill, and it still ends with success. With no such skill, it prints no line
   about the skills. When the scan fails, it prints
   `restore: cannot scan the skills: <error>. Run "tether doctor" to scan them.` to stderr.

### Restore a snapshot

No command restores a snapshot. Do these steps:

1. Stop the gateway:

   ```sh
   systemctl --user stop tether
   ```

2. Quit each `tether chat`.
3. Move `state.db`, `state.db-wal`, and `state.db-shm` out of the data dir.
4. Copy the snapshot to `state.db`:

   ```sh
   cp ~/.tether/snapshots/weekly-<date>.db ~/.tether/state.db
   ```

5. Start the gateway:

   ```sh
   systemctl --user start tether
   ```

### Move to a new host

1. Run `tether backup` on the old host.
2. Copy the archive and `~/.tether/.env` to the new host.
3. Install the binary on the new host. Refer to [Getting Started](Getting-Started).
4. Run `tether restore FILE` on the new host.
5. Run `tether setup` and answer yes at `Write the systemd unit?`. At the other questions,
   press Enter to keep the restored values.
6. Start the service: `systemctl --user enable --now tether`.

## Logs

`tether chat` and `tether gateway` write JSON lines to `logs/tether.log` in the data dir. The
log masks secrets. The file rotates at `log.max_size_mb` (default 10) and keeps
`log.max_files` (default 3) old files.

`--log-stderr` sends the log to stderr instead of the file. The systemd unit uses this flag,
so the log of the service is in the journal (`journalctl --user -u tether`), not in
`logs/tether.log`. To see more detail for one run, add `--log-level debug`.

The log viewer of the dashboard (System operations) keeps the last 2,000 lines in memory and shows the last 500, with the secrets masked. It works in both log modes, also when the service sends the log to journald. The start notice of the dashboard (`⚠ dashboard: on at …`) is in the same log, at the warn level.
