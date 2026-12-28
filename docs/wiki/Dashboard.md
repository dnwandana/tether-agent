# Dashboard

The gateway can serve a web page for the owner. The page has the chat, the prompts, and the
controls of Telegram and the CLI. Only the gateway serves it. `tether chat` never serves it.

The page needs Safari 16.4 (iOS 16.4), Chrome 111, Firefox 128, or a later version.

## Turn it on

Add this to `config.yaml`, then restart the gateway:

```yaml
dashboard:
  enabled: true
  listen: 127.0.0.1:8787
```

At start, the gateway writes this notice to stderr and to the log:

```text
⚠ dashboard: on at https://agent.tail1234.ts.net:8787
  A signed-in device can chat, approve commands, and change settings as the owner.
  Sign in: open the address and tap "Request access", or run
  tether dashboard link in a terminal on this host.
```

See [docs/CONFIG.md](https://github.com/dnwandana/tether-agent/blob/main/docs/CONFIG.md) for each
`dashboard.*` key.

## Sign in

There are two ways to sign in.

1. Request access. Open the address and tap "Request access". The page shows a 4-digit check
   code. Compare it with the code on the card in Telegram, or on a signed-in page. Tap Allow.
2. A link from a terminal. Run `tether dashboard link` on the host. Open the link in your
   browser.

The output of `tether dashboard link` looks like this:

```text
$ tether dashboard link
https://agent.tail1234.ts.net:8787/#code=K7QF-2M9X
The code works once and expires in 5 minutes.
```

A session lasts `dashboard.session_hours` hours (default 24). After that, the page shows
`Your session ended. Request access again.`

To sign out:

- Run `tether dashboard devices` to list the signed-in devices.
- Run `tether dashboard signout-all` to end every session. It needs a terminal.
- Use Revoke on the Approvals and security page of the dashboard.

## Reach it from a phone

The dashboard listens on one address. You choose how the phone reaches it.

### An SSH tunnel

Run this on the phone or the laptop:

```sh
ssh -L 8787:127.0.0.1:8787 user@host
```

Then open `http://localhost:8787`. Any local port works, because the loopback names are allowed
on any port. Plain HTTP on `localhost` is a secure context.

### Tailscale

1. Set `dashboard.listen` to the Tailscale address.
2. Put the MagicDNS name in `dashboard.allowed_hosts`.
3. Run `tailscale cert <name>`.
4. Set `dashboard.tls_cert` and `dashboard.tls_key` to the two files.

A renewed certificate loads with no restart.

### A VPN address

Set `dashboard.listen` to the address, for example the `tun0` address. After a reboot, the
address can be down. The listener tries again with a back-off of up to 1 minute.

### A TLS proxy

Use Caddy or nginx. Set `dashboard.public_url` and `dashboard.trusted_proxies`. For nginx, use
this block:

```nginx
location / {
    proxy_pass http://127.0.0.1:8787;
    proxy_http_version 1.1;
    proxy_buffering off;
    proxy_set_header Host $host;
    proxy_set_header X-Forwarded-For $remote_addr;
    proxy_set_header X-Forwarded-Proto $scheme;
}
```

The server also sends `X-Accel-Buffering: no` on the event stream.

## HTTPS and the browser

Voice notes, Copy, and notifications need HTTPS or `localhost`. On plain HTTP, the page hides
them and shows a note with a link to the HTTPS steps.

A browser opens at most 6 HTTP/1.1 connections to one host for all tabs. On plain HTTP, keep few
tabs open. Or use a TLS proxy with HTTP/2.

## Pages

The rail shows the pages in three groups: Work, Agent, and Host. Work has Chat, Sessions, Jobs, and
Goals. Agent has Approvals and security, Skills, Memory, and Models. Host has Usage, System, System
operations, and Access. Getting started is at the bottom of the rail. On a phone, the More sheet
shows the same groups, but not the pages that have a tab in the tab bar.

| Page | What it does |
|---|---|
| Chat | Talk to the agent, stream the answer, and attach files or voice notes. |
| Waiting for you | A tray with the open cards. The oldest card shows in full. Deny all, or approve all once. "Approve all once" skips each card that needs a tap. Such a card shows `This request needs your answer on its card. “Approve all” never answers it.` On a phone, the Waiting tab opens it. |
| Sessions | List the sessions of all channels. Read the transcript. Open, rename, fork, archive, unarchive, or export one. Child sessions fold under their parent. |
| Jobs | Show the brief, the cron jobs, their runs, and the held sends. The job form asks no card for the script, the target, or draft only. A new script is approved as it is now. An edit does not approve a changed script again. The page of a paused job shows the reason of the pause. A job that waits for a usage limit shows "waiting" and the time of its next run. |
| Goals | Show the goals of all sessions with their state and gates. |
| Approvals and security | Show the mode of each scope (Read-only, Guarded, or Auto), the Always answers, the approval log, and the signed-in devices. Set the mode of the dashboard scope. The approval log has a Reason column for the decisions of the check model of auto mode. On a phone, the detail of a row shows the reason. |
| Skills | Show the installed skills and the catalog. Install, update, or remove a skill. Read the files of a skill. A dangerous skill installs only from a terminal. See the last read of each skill and a "kept" chip. Keep or unkeep a skill. List the archived skills, and restore one. |
| Memory | Read, add, edit, and remove the rules, the memory, and the user profile. Undo a change on the server, so the entry keeps its place. Search the notes. The note `held-memory` shows the label "held, not used by the agent". |
| Models | Show the provider entries, their health, and the role table. An entry that the chain skips shows the end of the skip, for example "skipped until 18:40". The text has the date when the skip ends on another day. |
| Usage | Show the cost and the tokens by day and by model. Point at a bar, or tap it, to see the cost of that day. |
| System | Run the doctor. Show the MCP servers and the running work. For each MCP server, the page shows the tools that are read-class only from the hint of the server. |
| System operations | Show the masked config, make and list backups, show the restore steps, update, restart, and read the log. |
| Access | Approve a pairing code. Revoke an approved person. Deny a request. See the revoked people. |
| Getting started | Show each setup step with its next command. |

The dashboard shows Lucide icons in place of the emoji of Telegram. The words are the same on
each channel.

An answered card leaves a one-line record in the chat. The record lasts until the gateway
restarts. The approval log keeps the permanent record.

When the check model of auto mode blocks a command of a dashboard chat, the chat shows one
silent line with the Refused icon, the reason, and the command. The line has no button.

In Chat, the tool calls of one turn show in one steps block above the answer. The header of the
block shows the count of steps, the state, and the time. The state is running, done, or error. A
turn with a failed step shows `done · 1 failed`. A `todo_list` call shows no step.

During a turn, the block is open and shows the last 3 steps. The older steps fold into `N earlier
steps`. After the turn, the block closes. Tap the block to open it. Tap a step to open its details.

A running step shows its run time after 10 seconds, for example `running · 2m40s`. The
`delegate_task` step shows the time of the whole delegation. `clarify` and `request_secret` show no
time. A background delegation that runs for 3 minutes or more shows one status line below the
messages. The line changes each minute and shows the end, so the end line shows below the answer
with the results.

The memory change line shows as text. A `/memory delete`, `/memory tidy`, or saved held write
card shows as text with command lines, for example `Undo: /notice undo 42.a3f1`. The skill
curator card and the held memory writes go to Telegram only, except the held writes of a
`/memory tidy` that you start here. With no Telegram, `/memory held` and `/skills archived` show
them. A `/memory tidy` run holds each move of an entry from a note into a memory file, and each
write of new words into `memory.md`. `/memory held` also shows these writes.

The pages update by themselves when the data changes, when the page connects again, and when you
come back to the tab. Each page header shows the title, the main action of the page, the time of the
last update, the Refresh button, and a help link. A detail page of a job, a goal, or a skill also
shows a status chip, a line of facts, the More actions menu, and tabs. The address keeps the
selected tab. A page that cannot load shows the cause, the HTTP status, and Retry.

A long table shows 20 rows on each page. Choose 10, 20, 50, or 100 in Rows per page. Each table
keeps its choice in this browser. The Sessions, Skills, Jobs, Goals, and Memory pages keep the page
number in the address, so Refresh and the back links keep it. On a phone, each table row shows as
one list item. A page with 2 or more tables shows each table in a section with a count. On a phone,
tap the heading of a section to close it or to open it.

The theme follows the theme of the system by default. The theme menu at the right end of the status
bar sets System, Dark, or Light. On a phone, the status bar shows one line: the mode, the count of
running work, and the alarms Auto mode, Fallback, and Offline. The Status button opens the Status
sheet. The sheet shows the model, the running work, the spend of 24 h, the theme, the sound, and the
notifications.

The page shows each time in the time zone of your browser. A job schedule shows in that zone
too; the tooltip shows the cron expression and the zone of the host.

## Alerts

While a tab is open on a desktop, the page shows the count in the tab title as `(N) Tether Agent
Dashboard`. It plays a sound and shows a browser notification when a card opens. Turn the sound on
or off, and allow notifications, from the theme menu in the status bar. On a phone, use the Status
sheet. A phone browser freezes a hidden page. On a phone, Telegram stays the alert channel.

## Security

- Each request needs a session, also on loopback.
- A human tap approves each new device.
- A signed-in device is the owner.

See [Security](Security#dashboard).

## Troubleshooting

- `dashboard: off. Set dashboard.enabled: true and restart the gateway.` Turn the dashboard on
  in `config.yaml`.
- A port in use or a bad value keeps the dashboard off. The gateway keeps running. See the log
  and `tether doctor`.
- A wildcard listen address needs `dashboard.public_url` or `dashboard.allowed_hosts`.
- `Your session ended. Request access again.` Sign in again.
