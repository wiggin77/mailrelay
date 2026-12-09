# mailrelay

[![CI](https://github.com/wiggin77/mailrelay/actions/workflows/ci.yml/badge.svg?branch=master)](https://github.com/wiggin77/mailrelay/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/wiggin77/mailrelay)](https://github.com/wiggin77/mailrelay/releases/latest)
![Go version](https://img.shields.io/github/go-mod/go-version/wiggin77/mailrelay)
[![License](https://img.shields.io/github/license/wiggin77/mailrelay)](LICENSE)

`mailrelay` is a simple mail relay that accepts unauthenticated, unencrypted SMTP email and relays it to an authenticated, TLS-enabled SMTP server. Plus it's easy to configure.

## Use case

Some older appliances such as scanners, multi-function printers, RAID cards or NAS boxes with monitoring can only send email without any authentication or encryption. `mailrelay` can send those emails to your Gmail, Fastmail or other provider.

Run `mailrelay` on a local PC or server and set your device (e.g. scanner) to send mail to it. `mailrelay` listens on port 2525 by default. If your device can only send to port 25, set `local_listen_port` to `25` (see [Running as a systemd service](#running-as-a-systemd-service) for the permission this needs).

## Installing

Prebuilt binaries are available [here](https://github.com/wiggin77/mailrelay/releases/latest) for Linux (amd64, arm64), macOS (amd64, arm64), Windows (amd64) and OpenBSD (amd64). Each release includes a `SHA256SUMS` file for verifying downloads.

On Linux, for example:

```bash
sha256sum -c --ignore-missing SHA256SUMS
sudo install -m 755 mailrelay-linux-amd64 /usr/local/bin/mailrelay
```

To build from source instead (requires Go 1.27.4 or newer):

```bash
go install github.com/wiggin77/mailrelay@latest
```

or clone the repository and run `make build`.

## Encryption

`mailrelay` uses TLS to connect to your SMTP provider. By default implicit TLS connections are assumed, meaning the connection is established
using TLS at the socket level. This is in accordance with [RFC 8314 section 3](https://tools.ietf.org/html/rfc8314#section-3). These connections usually use port 465.

However, some providers do not adhere to this recommendation (I'm looking at you Office365!) and only support the legacy STARTTLS command, which expects a non-encrypted socket connection at first, which is then upgraded to TLS. To enable this, set `smtp_starttls` to `true` in your config. You may also need to set `smtp_login_auth_type` to `true` which enables the legacy [LOGIN authentication](https://www.ietf.org/archive/id/draft-murchison-sasl-login-00.txt) method.
These connections usually use port 587.

Prebuilt binaries use Go 1.27, whose TLS client rejects SHA-1 handshake signatures and RSA keys shorter than 1024 bits, and offers post-quantum key exchange (a larger TLS hello that some old servers mishandle). If an old SMTP server fails the TLS handshake, run `mailrelay` with the older defaults by setting the environment variable `GODEBUG=tlssha1=1,rsa1024min=0,tlsmlkem=0,tlssecpmlkem=0` (in a systemd unit, add `Environment=GODEBUG=...` under `[Service]`).

## Configuration

`mailrelay` reads a JSON file, `/etc/mailrelay.json` by default. Use `-config` to read a different file:

```bash
mailrelay -config=/home/myname/mailrelay.json
```

Example for Fastmail:

```json
{
    "smtp_server":   "smtp.fastmail.com",
    "smtp_port":     465,
    "smtp_starttls": false,
    "smtp_username": "username@fastmail.com",
    "smtp_password": "secretAppPassword",
    "local_listen_ip": "0.0.0.0",
    "local_listen_port": 2525,
    "allowed_senders": "/etc/mailrelay-senders.txt"
}
```

The file contains your SMTP password, so make it readable only by the user that runs `mailrelay`:

```bash
sudo chmod 600 /etc/mailrelay.json
```

> **Restrict who can send.** With `allowed_senders` left at its default (`"*"`) and `local_listen_ip` at `0.0.0.0`, anyone who can reach the port can send mail through your account. Set `allowed_senders` to a file listing your devices (see [Restricting who can send](#restricting-who-can-send)), and listen only on a LAN address if the host is reachable from the internet.

### Settings

Upstream SMTP server:

| Setting | Default | Description |
|---|---|---|
| `smtp_server` | (required) | Hostname of your provider's SMTP server. |
| `smtp_port` | `465` | Port of the SMTP server. Usually 465 for implicit TLS or 587 for STARTTLS. |
| `smtp_starttls` | `false` | Connect without encryption, then upgrade with STARTTLS. See [Encryption](#encryption). |
| `smtp_login_auth_type` | `false` | Use the legacy LOGIN authentication method instead of PLAIN. |
| `smtp_username` | (none) | Username for authentication. If omitted, `mailrelay` does not authenticate. |
| `smtp_password` | (none) | Password for authentication. Many providers require an app-specific password. |
| `smtp_helo` | `localhost` | Name `mailrelay` gives the upstream server in its HELO greeting. |
| `smtp_skip_cert_verify` | `false` | Accept any TLS certificate from the upstream server. Only for servers with self-signed or expired certificates, as it allows interception. |
| `smtp_timeout_secs` | `60` | How long to wait for the upstream server to respond or accept data (1 to 3600). The timer restarts whenever the upstream makes progress, so large messages on slow links are not cut off, but a whole relay attempt is capped at 5 times this value (5 minutes by default). Either way the sending device is told to retry later. Raise it if large messages over a slow uplink take longer than that cap to upload. |

Local listener (where your devices send mail):

| Setting | Default | Description |
|---|---|---|
| `local_listen_ip` | `0.0.0.0` | Address to listen on. `0.0.0.0` means all interfaces. |
| `local_listen_port` | `2525` | Port to listen on. |
| `allowed_senders` | `"*"` | `"*"` lets any IP address send. Otherwise, the path of a file listing the IP addresses and CIDR ranges allowed to send. See [Restricting who can send](#restricting-who-can-send). |
| `allowed_hosts` | `["*"]` | Recipient domains to accept mail for. `"*"` accepts any recipient. |
| `smtp_max_email_size` | `83886080` (80 MB) | Largest message accepted, in bytes. Keep it at or below your provider's limit. |
| `timeout_secs` | `300` | How long a sending device may stay idle before `mailrelay` disconnects it (1 to 3600). |
| `log_level` | `info` | One of `debug`, `info`, `warning` or `error`. |

### Command-line flags

| Flag | Description |
|---|---|
| `-config=<file>` | Config file to read. Default `/etc/mailrelay.json`. |
| `-verbose` | Log at debug level, overriding `log_level`. |
| `-test -sender=<address> -rcpt=<address>` | Send a test email and exit. See [Testing your configuration](#testing-your-configuration). |
| `-checkIP -ip=<address>` | Report whether `allowed_senders` lets an address send, then exit. Does not start the server. |

## Restricting who can send

By default `mailrelay` relays mail from any IP address that can reach it. To relay mail only from your own devices, give it an allowlist (also called a whitelist) of IP addresses and ranges.

1. Create a text file, for example `/etc/mailrelay-senders.txt`, with one entry per line:

   ```text
   # Office scanner
   192.168.1.20
   # Lab network
   10.0.5.0/24
   # IPv6 works too
   2001:db8::25
   fd00:1::/64
   ```

2. Point `allowed_senders` in your config at the file:

   ```json
   "allowed_senders": "/etc/mailrelay-senders.txt"
   ```

3. Check that each device is allowed (add `-config=<file>` if your config is not `/etc/mailrelay.json`):

   ```bash
   mailrelay -checkIP -ip=192.168.1.20
   ```

   This prints `IP address 192.168.1.20 is allowed to send email`, or `is NOT allowed` if no entry matches.

4. Restart `mailrelay`. The file is read only at startup, so restart after every change.

Each entry is one of:

- a single IPv4 or IPv6 address, such as `192.168.1.20` or `2001:db8::25`.
- a CIDR range, such as `192.168.1.0/24` (`192.168.1.0` to `192.168.1.255`) or `10.0.0.0/8` (every address starting with `10.`).

Blank lines and lines starting with `#` are ignored. If any other line is not a valid address or range, `mailrelay` refuses to start and reports the line number. Hostnames, dash ranges such as `192.168.1.10-192.168.1.20`, and exclusions are not supported. Cover a dash range with one or more CIDR ranges instead.

A device that is not on the list is refused as soon as it names a recipient, before it can send a message. It sees `550 5.1.1 User unknown in local recipient table (sender IP not allowed to relay)`, and `mailrelay` logs its address. The SMTP library `mailrelay` uses adds the "User unknown" text, but the recipient is not the problem. The device can still open a connection, so if the host can be reached from outside your network, also set `local_listen_ip` to a LAN address or block the port with a firewall.

If you use `-test` (see [Testing your configuration](#testing-your-configuration)), the list must include `127.0.0.1`. If `mailrelay` runs as a dedicated user (see [Running as a systemd service](#running-as-a-systemd-service)), that user must be able to read the file.

## Testing your configuration

Use the `-test` flag to send a test email through your SMTP provider:

```bash
./mailrelay -config=./mailrelay.json -test -sender=me@example.com -rcpt=you@example.com
```

`-test` starts its own copy of the relay on `local_listen_port` and sends the message to it from `127.0.0.1`, so:

- stop any running `mailrelay` first, or the test fails with "address already in use".
- if `allowed_senders` is a file, it must include `127.0.0.1`, or the test is rejected with `550`.

To check an address against `allowed_senders` without sending anything, see [Restricting who can send](#restricting-who-can-send).

## Example (Linux)

On a local PC (192.168.1.54), create `/etc/mailrelay.json` as in [Configuration](#configuration), then run:

```bash
mailrelay
```

Configure your scanner or other device to send SMTP mail to server `192.168.1.54:2525`. Each email will be relayed to `smtp.fastmail.com` using the credentials above, including any file attachments.

## Running as a systemd service

Install the binary to `/usr/local/bin/mailrelay` as in [Installing](#installing), and create the config file as above. Then create a system user to run it and give that user the config file:

```bash
sudo useradd --system --no-create-home --shell /usr/sbin/nologin mailrelay
sudo chown mailrelay /etc/mailrelay.json
sudo chmod 600 /etc/mailrelay.json
```

If you use an `allowed_senders` file, it must be readable by that user too.

Create `/etc/systemd/system/mailrelay.service`:

```ini
[Unit]
Description=Mail Relay Service
After=network.target
StartLimitIntervalSec=0

[Service]
Type=simple
User=mailrelay
Restart=always
RestartSec=5
ExecStart=/usr/local/bin/mailrelay
# Only needed to listen on a port below 1024, such as 25.
#AmbientCapabilities=CAP_NET_BIND_SERVICE

[Install]
WantedBy=multi-user.target
```

Start it now and at every boot:

```bash
sudo systemctl enable --now mailrelay
```

Logs go to the journal:

```bash
journalctl -u mailrelay -f
```

## Feedback

Send any questions or comments to wiggin77@warpmail.net
