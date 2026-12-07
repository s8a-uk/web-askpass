# askpw (web-askpass)

English | [日本語](README.ja.md)

![A command you run on a schedule asks for a password; askpw notifies you through a notify command you provide (a push notification or an email, for example); you type the password on a web page in any browser, on your phone or PC; the command goes on with it.](docs/overview.png)

`askpw` lets you answer the password, passphrase, PIN or OTP prompts of a command from a web browser, for example on your phone, instead of the terminal the command runs in. It wraps any command, which helps whenever input is asked for while you are away from the terminal: cron or systemd jobs, CI, long-running scripts and so on.

It runs the command in a pseudo-terminal (PTY). When the command asks for input, `askpw` opens a one-time URL, sends it to you through a notification command of your choice, and types what you enter into the command. The page can be published through a Cloudflare Tunnel protected by Cloudflare Access, so your server needs no open inbound port.

`askpw` is a single static binary with few moving parts, which keeps what handles your passwords small enough to read and audit:

- Its only dependency is [`golang.org/x/sys`](https://pkg.go.dev/golang.org/x/sys) (Go's own system-call package); everything else is the Go standard library. No cgo, no PTY or web framework, no Cloudflare SDK (it calls the API directly).
- The input page is one embedded HTML file with no external scripts, styles, fonts or images.
- At run time it needs nothing else, except `cloudflared` when you publish through Cloudflare and whatever your notify command uses.

Example: a nightly backup run by cron

```cron
30 3 * * *  /usr/local/bin/askpw run --label backup -- /usr/local/bin/backup.sh
```

1. `backup.sh` prints `Enter passphrase:` and waits.
2. Your phone gets a notification with a URL such as `https://ask.example.com/<token>`.
3. You sign in to Cloudflare Access with a one-time PIN sent to your email address, and enter the passphrase.
4. `askpw` writes it to the command. When the command ends, the page shows the exit code and the URL stops working.

## Contents

- [Requirements](#requirements)
- [Install](#install)
- [Quick start](#quick-start)
- [Commands](#commands)
- [Options and environment variables](#options-and-environment-variables)
- [Config file](#config-file)
- [Notifications](#notifications)
- [Exit codes](#exit-codes)
- [Security](#security)
- [Limitations](#limitations)
- [Development](#development)
- [License](#license)

## Requirements

- Linux on amd64 or arm64.
- For publishing through Cloudflare (`--publish cloudflared`):
  - [cloudflared](https://developers.cloudflare.com/cloudflare-one/connections/connect-networks/downloads/) 2025.4.0 or later (for `--token-file`), installed from Cloudflare's packages. It is not bundled.
  - A domain on Cloudflare, Zero Trust enabled on the account (in the dashboard, before `askpw cloudflare up`), and an API token (see [Cloudflare setup](#2-set-up-cloudflare)).
- For the sample notifiers: `curl`, `jq`, and an [ntfy](https://ntfy.sh/) server or topic, or Cloudflare Email Service.

## Install

Download the archive for your machine from [GitHub Releases](https://github.com/s8a-uk/web-askpass/releases) with `SHA256SUMS`, and check it:

```sh
v=0.1.0 arch=arm64   # or amd64
curl -fLO https://github.com/s8a-uk/web-askpass/releases/download/v$v/askpw_${v}_linux_$arch.tar.gz
curl -fLO https://github.com/s8a-uk/web-askpass/releases/download/v$v/SHA256SUMS
sha256sum --ignore-missing -c SHA256SUMS
gh attestation verify askpw_${v}_linux_$arch.tar.gz -R s8a-uk/web-askpass   # optional: build provenance
tar -xzf askpw_${v}_linux_$arch.tar.gz
sudo install -m 755 askpw_${v}_linux_$arch/askpw /usr/local/bin/
```

Each archive contains `askpw`, `LICENSE`, `README.md` and `README.ja.md`. `gh attestation verify` checks that the archive was built by this repository's release workflow.

With Go 1.27.2 or later you can also run `go install github.com/s8a-uk/web-askpass/cmd/askpw@latest`.

## Quick start

### 1. Try it locally

```sh
askpw run -- sudo -k true
```

Without a notification command, `askpw` logs the URL to stderr when the prompt appears:

```
askpw: waiting for input (sudo: [sudo] password for you:)
askpw: open http://localhost:2525/<token>
```

Open it in a browser on the same machine and enter your password. This mode (`--publish none`, the default) serves plain HTTP on `127.0.0.1:2525`.

### 2. Set up Cloudflare

Do this once per server. **Use one tunnel and one host name per server** (for example `ask-nas.example.com` and `ask-pi.example.com`); never share a tunnel token between servers (see [Limitations](#limitations)).

1. In the Cloudflare dashboard, enable Zero Trust on the account (this creates your team domain, `<team>.cloudflareaccess.com`).
2. Create an API token with these permissions:

   | Scope | Permission |
   |---|---|
   | Account | Cloudflare Tunnel: Edit |
   | Account | Access: Apps and Policies: Edit |
   | Account | Access: Organizations, Identity Providers, and Groups: Edit |
   | Zone | DNS: Edit |
   | Zone | Zone: Read |

   The names are those of the API documentation; the dashboard may word them slightly differently.
3. Run `askpw cloudflare up` as the user that will run `askpw run` (root for a root crontab):

   ```sh
   read -rs CLOUDFLARE_API_TOKEN && export CLOUDFLARE_API_TOKEN   # keeps the token out of the shell history
   sudo --preserve-env=CLOUDFLARE_API_TOKEN askpw cloudflare up \
     --hostname ask.example.com --access-email you@example.com
   ```

   It creates the tunnel and its ingress (`ask.example.com` → `http://127.0.0.1:2525`, everything else 404), the Access policy and application (email one-time PIN only, 24-hour sessions), then the proxied DNS record, in that order so that the host name never resolves without Access. It writes the tunnel token to `tunnel-token` (mode 600) and creates the config file (mode 600) next to it, here `/etc/askpw/config.toml`:

   ```toml
   # Created by "askpw cloudflare up".
   publish = "cloudflared"
   public_url = "https://ask.example.com"
   port = 2525

   [cloudflare]
   tunnel_name = "askpw-myserver"

   [access]
   team_domain = "myteam.cloudflareaccess.com"
   aud = "…"
   emails = ["you@example.com"]
   ```

   If the config file already exists, `askpw` never edits it; it prints the lines you need to add or change instead.

`askpw cloudflare status` shows what exists on Cloudflare and whether the config file matches. Running `up` again is safe; it applies changes such as a new list of `--access-email`. `askpw cloudflare down` deletes what `up` made (DNS record, Access application and policy, tunnel, `tunnel-token`) and tells you which lines to remove from the config file. It keeps the config file and the account's one-time PIN login method.

### 3. Add notifications and wrap your job

Install the sample notifier for ntfy (see [Notifications](#notifications)) and add it to the config file:

```toml
notify_cmd = "/usr/local/lib/askpw/ntfy.sh"
```

`ntfy.sh` reads its settings from the environment, so set them in the crontab:

```cron
NTFY_URL=https://ntfy.example.com
NTFY_TOPIC=askpw
30 3 * * *  /usr/local/bin/askpw run --label backup -- restic backup /srv
```

Or in a systemd service, with the notifier's settings in a file only root can read (unit files are readable by everyone):

```ini
[Service]
Type=oneshot
# /etc/askpw/notify.env (mode 600): NTFY_URL=https://ntfy.example.com, NTFY_TOPIC=..., one per line
EnvironmentFile=/etc/askpw/notify.env
ExecStart=/usr/local/bin/askpw run --label backup -- /usr/local/bin/backup.sh
```

More examples:

```sh
askpw run -- sudo -k /usr/local/sbin/maintenance              # sudo password
askpw run -- ssh-add /root/.ssh/id_ed25519                   # key passphrase
askpw run --allow-echo --prompt '(?i)otp code:\s*$' -- vpn-login   # OTP typed with echo on
```

## Commands

```
askpw run [options] -- command [args...]
askpw cloudflare up|status|down [options]
askpw version
```

`run` cannot be left out. Options can be written as `--label x`, `--label=x` or `-label x`. `askpw run -h` and `askpw cloudflare -h` list the options.

## Options and environment variables

Every setting has an option, an environment variable and a config file key: `--publish-timeout` ↔ `ASKPW_PUBLISH_TIMEOUT` ↔ `publish_timeout`. Keys in a table get the table name as a prefix (`[access]` `team_domain` ↔ `ASKPW_ACCESS_TEAM_DOMAIN`). The order is **option > environment variable > config file > default**.

Durations use Go's syntax: `300ms`, `30s`, `5m` (a string in the config file: `input_timeout = "5m"`). A plain number of seconds is an error. In environment variables, booleans are `true` or `false`, and lists are comma-separated.

`askpw run`:

| Option | Config key | Default | Meaning |
|---|---|---|---|
| `--config` | — (`ASKPW_CONFIG`) | see [Config file](#config-file) | Config file to read |
| `--lang` | `lang` | `en` | Language of messages and the page: `en` or `ja` |
| `--label` | `label` | command name | Name shown on the page and in notifications |
| `--prompt` | `prompt` | see below | Regular expression ([RE2](https://github.com/google/re2/wiki/Syntax)) matched against the last line of output |
| `--allow-echo` | `allow_echo` | `false` | Also answer prompts with echo on (OTP codes and the like) |
| `--no-output` | `no_output` | `false` | Do not copy the command's output to stdout. If stdout is closed (a pipe whose reader exited), copying stops and the command goes on |
| `--input-timeout` | `input_timeout` | `5m` | How long to wait for one input |
| `--max-repeats` | `max_repeats` | `3` | How many times the same prompt may be asked in a row (a wrong password asks again) |
| `--max-inputs` | `max_inputs` | `0` | How many different prompts to answer. At the next different prompt the command is stopped (`0`: no limit) |
| `--output-idle` | `output_idle` | `300ms` | How long the output must stop before checking for a prompt |
| `--unpublish-after` | `unpublish_after` | `1m` | After an answer, close the page **and the tunnel** if no prompt comes for this long, freeing the port. A later prompt opens them again with a new URL and a new notification (`0`: keep them open until the command ends) |
| `--close-grace` | `close_grace` | `5s` | How long to wait for the page to show the end (the command ended or the page is closing) before closing it |
| `--bind` | `bind` | `127.0.0.1` | IP address to listen on (or `localhost`) |
| `--port` | `port` | `2525` | Port to listen on (`0`: any free port, `none` only) |
| `--public-url` | `public_url` | `http://localhost:<port>` | Start of the page URL. With `cloudflared`, it must be `https://<host name>` only |
| `--publish` | `publish` | `none` | `none` or `cloudflared` |
| `--cloudflared` | `cloudflared` | `cloudflared` | Path of cloudflared. Like `notify_cmd`, it must be owned by you or root and not writable by group or others |
| `--publish-timeout` | `publish_timeout` | `30s` | How long to wait for the tunnel to connect |
| `--notify-cmd` | `notify_cmd` | none | Path of an executable that gets each event as JSON on stdin |
| `--notify-timeout` | `notify_timeout` | `10s` | Time limit of one notification |
| `--verbose` | `verbose` | `false` | Also log HTTP requests and other details |
| — | `[access]` `team_domain`, `aud`, `emails` | — | Access settings; required with `cloudflared` (written by `cloudflare up`) |

The default prompt is `(?i)(password|passphrase|passcode|verification code|pin)[^\n]*[:：]\s*$`. A prompt is answered only when the output has stopped for `--output-idle`, the last line matches, and the terminal has echo off (unless `--allow-echo`).

`askpw cloudflare up|status|down`:

| Option | Config key | Default | Meaning |
|---|---|---|---|
| `--hostname` | — (the host of `public_url`) | — | Public host name, e.g. `ask.example.com` |
| `--access-email` | `[access]` `emails` | — | Email address allowed by Access (repeatable; at least one for `up`). `up` only |
| `--tunnel-name` | `[cloudflare]` `tunnel_name` | `askpw-<this machine's host name>` | Tunnel name |
| `--port` | `port` | `2525` | Local port the tunnel forwards to. `up` only |
| `--config`, `--lang` | | | As for `run` |

On the first `up`, before a config file exists, `--hostname` and `--access-email` are required. `--config` may name a file that does not exist yet only for `up`, which creates it. `status` compares Cloudflare with the config file itself, not with options or environment variables. Every `up` sets the Access application and policy again, so rules and policies added in the dashboard are removed; `status` reports them.

Other environment variables:

| Name | Used by | Meaning |
|---|---|---|
| `CLOUDFLARE_API_TOKEN` | `cloudflare` | API token (required). Never stored |
| `CLOUDFLARE_ACCOUNT_ID` | `cloudflare` | Account ID (optional; by default the zone's account) |
| `TUNNEL_TOKEN` | `run` | Used, and passed to cloudflared, only when `tunnel-token` does not exist (for containers) |

`askpw` removes `TUNNEL_TOKEN`, `TUNNEL_TOKEN_FILE` and `CLOUDFLARE_API_TOKEN` from the environment of the command and the notifier; other variables, such as a notifier's `NTFY_TOKEN` set in a crontab, reach the command too. It runs the command with `LC_ALL=C.UTF-8` (so most prompts are in English).

## Config file

`askpw` reads the first one found of:

1. `--config` or `ASKPW_CONFIG`
2. `$XDG_CONFIG_HOME/askpw/config.toml` (default `~/.config/askpw/config.toml`)
3. `/etc/askpw/config.toml`

Only one file is read; files are not merged. The file must be owned by you or root and must not be writable by group or others; otherwise `askpw` refuses to start. `tunnel-token` lives in the same directory and must be owned by the user running `askpw` with no group or other permissions. If `askpw run` runs as another user than the one who ran `cloudflare up`, change the owner of both files.

The file is a subset of [TOML](https://toml.io/) read by a small built-in parser. Anything it accepts means the same in real TOML; anything else is an error with the line number (never silently ignored), as are unknown tables and keys and values of the wrong type.

| Supported | Example |
|---|---|
| Comments, also after a value | `# comment` |
| `key = value` with a bare key (letters, digits, `_`, `-`) | `port = 2525` |
| Basic strings with escapes `\" \\ \b \t \n \f \r \uXXXX \UXXXXXXXX` | `public_url = "https://ask.example.com"` |
| Literal strings (no escapes; handy for regular expressions) | `prompt = '(?i)otp code:\s*$'` |
| Decimal integers, optionally signed | `max_repeats = 3` |
| Booleans | `allow_echo = true` |
| Arrays of strings on one line (trailing comma allowed) | `emails = ["you@example.com", "other@example.com"]` |
| One level of tables: `[cloudflare]`, `[access]` | `[access]` |

Not supported: quoted or dotted keys, nested tables (`[a.b]`), arrays of tables (`[[a]]`), inline tables (`{ ... }`), multi-line strings, arrays spanning lines or holding non-strings, floats, dates and times, `_` in numbers, hex/octal/binary numbers. Durations are strings (`"5m"`).

## Notifications

`--notify-cmd` is the path of one executable. It is run once per event with no arguments and no shell (a path containing spaces works), with one JSON object on stdin. Events are sent one at a time, in order. Its stdout is discarded and its stderr goes to `askpw`'s stderr. Failures and timeouts (`--notify-timeout`) are only logged; they never stop the command. If the path does not exist, is not executable, or can be changed by someone other than you or root (not owned by you or root, or writable by group or others), `askpw run` exits with 125 before starting the command. On a timeout, the notifier and everything it started are killed. The notifier inherits `askpw`'s environment (without the tokens above), so set per-job values as environment variables:

```sh
NTFY_TOPIC=backup askpw run --notify-cmd /usr/local/lib/askpw/ntfy.sh -- restic backup /srv
```

The URL appears only in the JSON. When a notifier is set, `askpw` does not log the URL.

```json
{"version":1,"event":"prompt","time":"2026-12-06T03:30:12+09:00","session":"a1b2c3d4","label":"backup","host":"myserver",
 "prompt":"Enter passphrase:","count":1,"secret":true,"url":"https://ask.example.com/…","expires_at":"2026-12-06T03:35:12+09:00"}
{"version":1,"event":"done","time":"2026-12-06T03:41:03+09:00","session":"a1b2c3d4","label":"backup","host":"myserver","code":0,"reason":"exit"}
```

| Field | Events | Meaning |
|---|---|---|
| `version` | all | `1` |
| `event` | all | `prompt` (the page is reachable and waiting) or `done` (the page and the tunnel are closed) |
| `time` | all | RFC 3339 |
| `session` | all | ID of this run (8 hex digits); links `prompt` and `done` |
| `label`, `host` | all | `--label` and the host name |
| `prompt` | `prompt` | Last line of the prompt |
| `count` | `prompt` | Attempt number for the same prompt (from 1) |
| `secret` | `prompt` | `true` if echo is off |
| `url` | `prompt` | Page URL. Treat it as a secret. It changes when the page is opened again after `--unpublish-after` |
| `expires_at` | `prompt` | Deadline of this input (RFC 3339) |
| `code` | `done` | Exit code of `askpw` |
| `reason` | `done` | `exit`, `timeout`, `max_repeats`, `max_inputs`, `publish_failed` or `signal` |

`done` is sent even when no prompt appeared, so you can also use it to learn that a job finished (filter it in your script if you do not want it). The JSON does not depend on `--lang`. Ignore unknown fields: new fields may be added without changing `version`.

`askpw` sends no notification by itself: you provide the notify command. [`examples/notifiers/`](examples/notifiers/) in this repository has two samples; they are not in the release archives. Both need `curl` and `jq` and never put the URL, a token, the topic or an address in command-line arguments. On a public ntfy server without access control, the topic name is the only secret: use a long random one, or `NTFY_TOKEN` or your own server.

| Sample | Sends | Environment |
|---|---|---|
| [`ntfy.sh`](examples/notifiers/ntfy.sh) | A push notification through [ntfy](https://ntfy.sh/) | `NTFY_URL` (server URL), `NTFY_TOPIC`, optionally `NTFY_TOKEN` (access token) |
| [`cloudflare-email.sh`](examples/notifiers/cloudflare-email.sh) | An email through the [Cloudflare Email Service](https://developers.cloudflare.com/email-service/) REST API | `CF_MAIL_ACCOUNT_ID`, `CF_MAIL_TOKEN` (an API token with only the "Email Sending: Edit" permission; `askpw` does not pass `CLOUDFLARE_API_TOKEN` to notifiers), `CF_MAIL_FROM`, `CF_MAIL_TO` |

For `cloudflare-email.sh`, onboard the sender's domain to Email Sending in the dashboard. Sending to a verified destination address of your account (Email Routing → Destination Addresses) is free on every plan; other recipients need the Workers Paid plan. Some mail services open links in mail to scan them: with `cloudflared` they stop at the Access login, but in `none` mode such a scanner could take the page first.

To use a sample, read it, then install the copy of your version's tag:

```sh
curl -fLO https://raw.githubusercontent.com/s8a-uk/web-askpass/v$v/examples/notifiers/ntfy.sh
sudo install -D -m 755 ntfy.sh /usr/local/lib/askpw/ntfy.sh
```

## Exit codes

`askpw run`:

| Code | Meaning |
|---|---|
| the command's code | The command ended by itself (`reason: exit`) |
| 128 + N | The command was killed by signal N, or `askpw` got signal N (SIGTERM, SIGHUP, SIGINT) and stopped it (`reason: signal`) |
| 124 | `askpw` stopped the command: no input before `--input-timeout`, the same prompt more than `--max-repeats` times, a prompt after `--max-inputs` different prompts, or the page could not be published (`timeout`, `max_repeats`, `max_inputs`, `publish_failed`) |
| 125 | Error in `askpw` itself (options, config file, PTY, missing cloudflared or tunnel token, …). The command was not started |
| 126 | The command cannot be run |
| 127 | The command was not found |

To stop the command, `askpw` sends SIGTERM and, after 10 seconds, SIGKILL. As with `timeout(1)`, a command can also exit with 124–127 by itself.

`askpw cloudflare`: 0 on success, 1 on failure, 2 on a usage error.

## Security

- **What protects the page.** The URL holds a random 256-bit token. With `cloudflared`, Cloudflare Access lets only the allowed email addresses reach it, and `askpw` checks the Access JWT of every request itself (signature, audience, issuer, expiry, email). The first browser that opens the page is bound to it; others get 403. The URL expires when the command ends.
- **Link previews and scanners** that fetch the URL without running JavaScript do not take the page: binding happens on a POST sent by the page's JavaScript, not on GET. A scanner that runs JavaScript stops at the Access login with `cloudflared`, but could take the page in `none` mode.
- **Phishing.** The URL is always your own fixed host name; check it, and the host name and label shown on the page, before typing a password.
- **What is shown.** The page and notifications show only the label, host name and the last line of the prompt, never the command's output or arguments. The log has the last line of each prompt, and the page URL when there is no notify command (so you can open it); it never has the PTY output or other URL paths, and requests only with `--verbose` (method, kind of request and status). Control characters in input are rejected.
- **What Cloudflare sees.** The input passes through Cloudflare in plain text inside TLS. There is no end-to-end encryption.
- **`none` mode** serves plain HTTP and the URL is the only key: anyone who has it can take the page first. They cannot read your password that way (you would get 403 and not type it), but they can send wrong values. Use `cloudflared` to reach the page from the internet, or put your own reverse proxy with authentication in front.
- **Prompt detection is heuristic.** A false match would send your secret to the command at the wrong moment; echo-on prompts are answered only with `--allow-echo`. A value is written only to the command, but the command may print or log it. With echo on, `askpw` removes the echoed value from the output as best it can (a program that redraws the line may still show it). If the command turns echo on again before the answer is written (it gave up waiting, for example), the answer is not written.
- **Secrets in memory.** `askpw` disables core dumps and reading its memory by other processes (`PR_SET_DUMPABLE`) and clears the copies of input it makes, but the buffers that read the PTY are not cleared and Go strings made while parsing JSON cannot be cleared before garbage collection, and memory may be swapped out. root on the server can read everything.
- **Tokens.** The tunnel token stays in `tunnel-token` (mode 600) and is passed to cloudflared as a file path; `askpw` refuses to start if the file is readable by others. Anyone with the token can take over where the host name points (they still have to pass Access); if it leaks, run `cloudflare down` and `up` again. The API token is read from the environment only for `askpw cloudflare` and never stored.
- **The config file can run commands** (`notify_cmd` runs with `askpw`'s privileges), which is why it must not be writable by others. Keep the directories that hold it, `tunnel-token`, the notify command and cloudflared writable only by you or root as well: `askpw` checks the files, not their directories.

## Limitations

### Commands that do not work

`askpw` is for commands that ask for input, get an answer and then run to the end. It does not work with:

- **Commands that stay interactive after the answer:** `askpw` does not pass its own standard input to the command and the page shows only the prompt lines, so after the first answer nothing else can be typed and the command waits forever.
- **Commands that ask outside the terminal:** commands that ask in a GUI dialog, or read input without a terminal.

### Other limitations

- **One tunnel token, one server.** Requests to a tunnel go to any of its connected cloudflared processes, so a token shared by two servers sends the page to the wrong one. Give each server its own tunnel and host name. `cloudflare up` refuses to reuse a tunnel that is connected now when there is no local `tunnel-token`.
- **One open page per server.** If a second job on the same server needs input while the first one's page is open, the second cannot get the port and stops with 124 (`publish_failed`). Jobs that never prompt do not open the port, and a page is closed `--unpublish-after` after the last answer.
- `--max-repeats` and `--max-inputs` tell prompts apart by the text of their last line. Two different questions with the same text count as the same prompt asked again; a prompt whose text changes each time (a countdown of attempts left) counts as a new one.
- **Prompts that cannot be detected:** output that never stops (spinners, progress bars) because detection waits for `--output-idle`; Python prompts that are not flushed; full-screen (curses) programs, which also need `TERM`, which cron does not set. Prompts written straight to `/dev/tty` are fine, since the command runs in a PTY.
- `--input-timeout` starts only when a prompt is detected. If a prompt is not detected (including an echo-on prompt without `--allow-echo`), `askpw` waits as long as the command does; limit the whole job with `timeout(1)` or systemd's `TimeoutStartSec=` if needed.
- Prompts in other languages or formats need `--prompt`. The syntax is RE2 (no look-around or back-references).
- `askpw`'s own stdin is not passed to the command; input comes only from the page.
- The default port 2525 is also used by some mail relays. If it is taken, set `port` (and rerun `cloudflare up` so the tunnel forwards to it).
- If `askpw` is killed with SIGKILL, cloudflared is stopped too, but Cloudflare may keep answering 502 for about a minute.
- Linux amd64 and arm64 only.

## Development

Everything runs in the development container through Docker Compose; Go is not needed on the host.

| Command | What it does |
|---|---|
| `make image` | Build the development image |
| `make build` | Build `bin/askpw` |
| `make test` | Unit tests |
| `make e2e` | End-to-end tests (several minutes) |
| `make lint` | `gofmt -l` and `go vet` |
| `make fmt` | `gofmt -w` |
| `make dist` | Build `dist/askpw_<version>_linux_{amd64,arm64}.tar.gz` and `dist/SHA256SUMS` |
| `make shell` | Shell in the container |
| `make clean` | Remove `bin/` and `dist/` |

The version comes from `git describe` (override with `make dist VERSION=0.1.0`). Pushing a tag `v*` runs the tests and builds the release with `make dist-local` (the same as `make dist`, without the container), attests the archives and publishes them on GitHub Releases.

To add a language, add `internal/msg/locales/<code>.json` with the same keys as `en.json`; `make test` checks that the keys and format verbs match English.

## License

[MIT](LICENSE)
