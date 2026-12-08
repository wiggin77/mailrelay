# mailrelay

[![CI](https://github.com/wiggin77/mailrelay/actions/workflows/ci.yml/badge.svg?branch=master)](https://github.com/wiggin77/mailrelay/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/wiggin77/mailrelay)](https://github.com/wiggin77/mailrelay/releases/latest)
![Go version](https://img.shields.io/github/go-mod/go-version/wiggin77/mailrelay)
[![License](https://img.shields.io/github/license/wiggin77/mailrelay)](LICENSE)

`mailrelay` is a simple mail relay that can take unauthenticated SMTP emails (e.g. over port 25) and relay them to authenticated, TLS-enabled SMTP servers. Plus it's easy to configure.

Prebuilt binaries are available [here](https://github.com/wiggin77/mailrelay/releases/latest) for Linux (amd64, arm64), MacOS (amd64, arm64), Windows (amd64) and OpenBSD (amd64). Each release includes a `SHA256SUMS` file for verifying downloads.

## Use case

Some older appliances such as scanners, multi-function printers, RAID cards or NAS boxes with monitoring, can only send email without any authentication or encryption over port 25. `mailrelay` can send those emails to your Gmail, Fastmail or other provider.

Run `mailrelay` on a local PC or server and set your device (e.g. scanner) to send mail to it.

`mailrelay` can be compiled for any Go supported platform including Linux, MacOS, Windows.

## Encryption

`mailrelay` uses TLS to connect to your SMTP provider. By default implicit TLS connections are assumed, meaning the connection is established
using TLS at the socket level. This is in accordance with [RFC 8314 section 3](https://tools.ietf.org/html/rfc8314#section-3). These connections usually use port 465.

However, some providers do not adhere to this recommendation (I'm looking at you Office365!) and only support the legacy STARTTLS command, which expects a non-encrypted socket connection at first, which is then upgraded to TLS. To enable this, set `smtp_starttls` to `true` in your config. You may also need to set `smtp_login_auth_type` to `true` which enables the legacy [LOGIN authentication](https://www.ietf.org/archive/id/draft-murchison-sasl-login-00.txt) method.
These connections usually use port 587.

Prebuilt binaries use Go 1.27, whose TLS client rejects SHA-1 handshake signatures and RSA keys shorter than 1024 bits, and offers post-quantum key exchange (a larger TLS hello that some old servers mishandle). If an old SMTP server fails the TLS handshake, run `mailrelay` with the older defaults by setting the environment variable `GODEBUG=tlssha1=1,rsa1024min=0,tlsmlkem=0,tlssecpmlkem=0` (in a systemd unit, add `Environment=GODEBUG=...` under `[Service]`).

## Testing your configuration

You can send a test email using the `-test` flag. A email will be sent using the SMTP provider specified in your `mailrelay.json` configuration.

```bash
./mailrelay -config=./mailrelay.json -test -sender=dlauder@warpmail.net -rcpt=ender.wiggin@warpmail.net
```

## Example (Linux)

On local PC (192.168.1.54) create file `/etc/mailrelay.json` with contents:

/etc/mailrelay.json

```json
{
    "smtp_server":   "smtp.fastmail.com",
    "smtp_port":     465,
    "smtp_starttls": false,
    "smtp_username": "username@fastmail.com",
    "smtp_password": "secretAppPassword",
    "smtp_max_email_size": 10485760,
    "smtp_login_auth_type": false,
    "smtp_helo": "smtp.example.com",
    "local_listen_ip": "0.0.0.0",
    "local_listen_port": 2525,
    "allowed_hosts": ["*"],
    "timeout_secs": 30
}
```

Notes on the configuration:

- `smtp_helo` is optional - when given the client will present itself
  to the upstream with the given name.
- `smtp_username` is optional - if given the client will attempt to
  authenticate itself with the server.  You should also give a password
  in this case.
- `smtp_timeout_secs` is optional (default 60) - how long to wait for the
  upstream server to respond or accept data before giving up on a relay
  attempt. The timer restarts whenever the upstream server makes progress,
  so large messages on slow links are not cut off, but a whole relay attempt
  is capped at 5 times this value (5 minutes by default). Either way the
  sending device is told to retry later. Raise it if large messages over a
  slow uplink take longer than that cap to upload.
- `allowed_senders` is optional (default `"*"`, anyone may send). Set it to
  the path of a file listing the IP addresses and CIDR ranges (e.g.
  `192.168.1.0/24`) allowed to send through `mailrelay`, one per line. Blank
  lines and lines starting with `#` are ignored, and `mailrelay` refuses to
  start if any other line is not a valid address or range. To test an address,
  run `mailrelay -checkIP -ip=192.168.1.100`.
- `timeout_secs` (default 300) is how long a sending device may stay idle
  before `mailrelay` disconnects it.

Run `mailrelay`,

```Bash
./mailrelay
```

Default location for configuration file is `/etc/mailrelay.json` but can be changed via `--config` flag. For example,

```bash
mailrelay --config=/home/myname/mailrelay.json
```

Configure your scanner or other device to send SMTP mail to server `192.168.1.54:2525`. Each email will be relayed to `smtp.fastmail.com` using the credentials above, including any file attachments.

## Example 2 (Linux - Systemd service)

Create configuration file as above, and also create,

/etc/systemd/system/mailrelay.service

```ini
[Unit]
Description=Mail Relay Service
After=network.target
StartLimitIntervalSec=0

[Service]
Type=simple
Restart=always
RestartSec=5
ExecStart=/usr/local/bin/mailrelay

[Install]
WantedBy=multi-user.target
```

Copy `mailrelay` to `/usr/local/bin/`.

Run,

```Bash
sudo systemctl start mailrelay
sudo systemctl enable mailrelay
```

Now `mailrelay` runs as a service daemon and will automatically start after reboot.

## Releasing

Releases are built by GitHub Actions. Push a tag starting with `v` from `master`:

```bash
git tag v1.06
git push origin v1.06
```

The [release workflow](.github/workflows/release.yml) runs the tests, builds binaries for every platform with `make dist`, and publishes a GitHub release with notes generated from the pull requests merged since the previous tag. Tags containing a `-` (e.g. `v1.06-rc1`) are published as pre-releases. Run `make dist` locally to produce the same binaries in `dist/`.

## Feedback

Send any questions or comments to wiggin77@warpmail.net
