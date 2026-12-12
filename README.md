# jnlp2html5

jnlp2html5 is a browser-based KVM console for boards that ship a
javaws (JNLP) viewer. It implements the board-side protocols in Go and
serves the console over HTTP(S): video, keyboard and mouse, host power
control, and virtual media, without plugins or per-client installs.

The viewer runs as a single static binary on any Linux host — a
workstation, server, or VM next to the board, or a small appliance on
the same network. systemd and OpenWrt units are provided under
`deploy/`; OpenWrt support exists because the binary is small enough
for router-class hardware, not because that is its primary deployment.

## Supported boards

| ID    | Board              | Protocols                                       |
|-------|--------------------|-------------------------------------------------|
| `ami` | AMI MegaRAC (BMC)  | Single-port tunnel, IVTP, SOC video, IUSB media |

Run `./jnlp2html5 -list-boards` for the boards compiled into a build.
Board support is additive: each board is a driver package under
`internal/boards/<id>/` behind the `board.Driver` interface. See
[docs/adding-a-board.md](docs/adding-a-board.md).

## Quick start

Build from source (Go 1.27+, no dependencies):

```sh
go build -o jnlp2html5 ./cmd/jnlp2html5
./jnlp2html5 -serve :8080 -bmc <ip>
```

Open `http://localhost:8080` and sign in with the board account. By
default the web UI binds to localhost only; add `-allow-remote` to
also accept connections from other hosts on the network. With
`-bmc` set, credentials are forwarded to the board, which validates
them and creates a web session; jnlp2html5 then downloads a fresh
launch descriptor with that session and connects. Passwords are not
stored. Only the board session cookie is retained, in memory, so that
a dropped connection can be re-established (see
[Behavior](#behavior)).

Alternatives to `-bmc`:

- Start with a descriptor file: `./jnlp2html5 -jnlp viewer.jnlp -serve :8080`
- On the sign-in page, under "More options", upload a `.jnlp` file or
  paste a session token.

On AMI boards, descriptor tokens are single-use: after a successful
connection the token is consumed, so reconnecting requires a new
descriptor or a `-bmc` sign-in.

For UI development without hardware, `-demo` serves a synthetic screen:

```sh
./jnlp2html5 -demo -serve :8080
```

## Configuration

Flags take precedence over environment variables.

| Flag | Environment | Description |
|---|---|---|
| `-board` | `JNLP2HTML5_BOARD` | Board driver ID (default `ami`) |
| `-serve`, `-addr` | `JNLP2HTML5_SERVE`, `JNLP2HTML5_ADDR` | Listen address, e.g. `:8080` (wildcard binds localhost only unless `-allow-remote` is set) |
| `-allow-remote`, `-public` | `JNLP2HTML5_ALLOW_REMOTE`, `JNLP2HTML5_PUBLIC` | Allow remote (non-localhost) connections: wildcard listen addresses bind all interfaces instead of loopback only |
| `-bmc` | `JNLP2HTML5_BMC` | Board host; forward sign-in credentials to the board |
| `-auth-user`, `-auth-pass` | `JNLP2HTML5_AUTH_USER`, `JNLP2HTML5_AUTH_PASS` | Local web UI account, used only when `-bmc` is unset |
| `-tls-cert`, `-tls-key` | `JNLP2HTML5_TLS_CERT`, `JNLP2HTML5_TLS_KEY` | Serve the web UI over HTTPS (both required) |
| `-cdrom`, `-hd`, `-fd` | `JNLP2HTML5_CDROM`, `JNLP2HTML5_HD`, `JNLP2HTML5_FD` | Media images mounted at startup |
| `-cd-writable`, `-hd-writable`, `-fd-writable` | — | Mount writable (default read-only) |
| `-jnlp` | — | Connect from a descriptor file at startup |
| `-out`, `-frames` | — | Capture mode without `-serve`: write PNG frames and exit |
| `-demo` | — | Synthetic screen; no board connection |
| `-quiet` | — | Suppress per-packet and per-frame log output |
| `-list-boards` | — | List compiled-in board drivers and exit |
| `-version` | — | Print version and exit |

Media can be mounted and ejected from the web UI during a session.

## Deployment

Release builds are published on the GitHub Releases page: static
binaries for seven architectures, plus native packages built with
[nfpm](https://nfpm.goreleaser.com):

| Format | Architectures | Install |
|---|---|---|
| `.deb` | amd64, arm64, armhf, i386, mipsel, mips, riscv64 | `dpkg -i jnlp2html5_<version>_<arch>.deb` |
| `.rpm` | x86_64, aarch64, armv7hl, i386, mipsel, mips, riscv64 | `dnf install jnlp2html5-<version>-1.<arch>.rpm` |
| `.apk` | x86_64, aarch64, armv7, x86, riscv64 | `apk add --allow-untrusted jnlp2html5_<version>_<arch>.apk` |
| `.ipk` (OpenWrt) | x86_64, aarch64_cortex-a53, arm_cortex-a7, i386, mipsel_24kc, mips_24kc, riscv64_generic | `opkg install jnlp2html5_<version>_<arch>.ipk` |

Packages install the binary to `/usr/bin/jnlp2html5`. The deb, rpm,
and apk packages also install the systemd unit and create the
`jnlp2html5` system user. The ipk installs the OpenWrt init script.
Configuration examples are installed as
`/etc/jnlp2html5/jnlp2html5.env.example` (systemd) or
`/etc/jnlp2html5/jnlp2html5.conf.example` (OpenWrt); copy one to
the active configuration path, edit it, and enable the service. The
ipk architecture names are OpenWrt target names; for other arm64
targets, install with `opkg install --force-architecture`.

Each release includes `checksums.txt` with SHA-256 sums of all assets.

To build the same artifacts locally:

```sh
make release   # static binaries in dist/
make packages  # + deb/rpm/apk/ipk in dist/packages/ (requires nfpm)
```

`make router` is kept as an alias for `release`, for existing scripts.

Binaries are also available without packages, for manual installation
as shown below. The amd64 and arm64 builds are the primary targets;
the remaining architectures cover hardware commonly used with
OpenWrt and other small appliances.

### systemd

```sh
cp dist/jnlp2html5-<arch> /usr/bin/jnlp2html5
useradd --system --no-create-home jnlp2html5
mkdir -p /etc/jnlp2html5
cp deploy/jnlp2html5.env.example /etc/jnlp2html5/jnlp2html5.env
chmod 600 /etc/jnlp2html5/jnlp2html5.env
cp deploy/systemd/jnlp2html5.service /etc/systemd/system/
systemctl daemon-reload && systemctl enable --now jnlp2html5
journalctl -u jnlp2html5
```

Edit `/etc/jnlp2html5/jnlp2html5.env` first (board address, listen
address). The unit runs the binary as user `jnlp2html5`; adjust if
media images must be readable.

### OpenWrt

```sh
cp dist/jnlp2html5-<arch> /usr/bin/jnlp2html5
cp deploy/openwrt/jnlp2html5 /etc/init.d/jnlp2html5
chmod +x /etc/init.d/jnlp2html5
mkdir -p /etc/jnlp2html5
cp deploy/openwrt/jnlp2html5.conf.example /etc/jnlp2html5/jnlp2html5.conf
chmod 600 /etc/jnlp2html5/jnlp2html5.conf
/etc/init.d/jnlp2html5 enable && /etc/init.d/jnlp2html5 start
logread -e jnlp2html5
```

This is the same binary and configuration model as the systemd unit;
the init script is included for hosts where OpenWrt is the operating
system.

## Architecture

```
cmd/jnlp2html5    command entry point: flags, board selection, wiring
internal/
  core        interfaces shared by all boards: KVMClient, FrameDecoder,
              MediaBackend, WebLogin; semantic power commands; errors
  board       Driver interface, board Profile, driver registry
  jnlp        launch descriptor parsing (argument names from Profile)
  session     connection lifecycle: decode, publish, media, reconnect
  web         HTTP server, frame hub, browser UI
  boards/
    ami       AMI MegaRAC driver: transport/ivtp (protocol and HID),
              socvideo (decoder), vmedia (IUSB media), webui (login)
```

A board driver translates between its wire protocol and the `core`
interfaces. Nothing outside `internal/boards/<id>/` contains
board-specific protocol code. Adapters for the AMI driver are in
`internal/boards/ami/ami.go`.

`internal/session/session_test.go` contains a fake board driver that
exercises the generic core end to end. It is a regression test and a
starting point for new drivers; see
[docs/adding-a-board.md](docs/adding-a-board.md).

## Behavior

- Decoding is unconditional. `internal/session` passes every video
  frame to the decoder, even with no viewers attached, and only
  encodes and distributes JPEG while at least one client is streaming.
  Some codecs (AMI SOC) are differential: skipping a frame corrupts
  all following frames. This is a property of the session layer, not
  of individual drivers.
- If the connection drops, the session reconnects automatically with
  backoff (2s, doubling to a 30s cap), fetching a fresh descriptor
  with the retained board session. If the board reports the session
  expired, reconnecting stops and the UI asks the user to sign in
  again. Explicit disconnect and logout always stop reconnecting.
- `GET /api/info` returns version, uptime, whether board sign-in
  forwarding is configured, connected stream count, and published
  frame count.
- On memory-constrained hosts, set `GOMEMLIMIT` (for example
  `64MiB`) in the service environment. The provided units show where.

## Security

- Sign-in in board mode is validated by the board. Failed attempts are
  rate-limited per source address (5 per minute). Sessions use an
  HttpOnly, `SameSite=Strict` cookie. Responses set `nosniff`,
  `SAMEORIGIN`, and `no-referrer` headers; login and API responses are
  `no-store`.
- By default the web UI is served over HTTP, including credentials
  submitted to this service. Use `-tls-cert`/`-tls-key`, or restrict
  access to a trusted network. The process prints a warning at startup
  when HTTP is combined with sign-in.
- A wildcard listen address (`-serve :8080`) binds to loopback
  only, so the console is reachable from the host itself. Pass
  `-allow-remote` (or set `JNLP2HTML5_ALLOW_REMOTE=1`) to bind all
  interfaces for access from other hosts. The provided systemd and
  OpenWrt examples set this explicitly, as those deployments serve
  the LAN. An explicitly named listen host (`-serve <ip>:8080`)
  is always used as written.
- There is no separate user database in board mode: anyone who can
  sign in to the board can use the console, with that account's
  privileges. Bind the listen address to the intended interface (for
  example `-serve <ip>:8080`) and apply host firewall rules
  accordingly.

## Development

```sh
make test vet fmt build   # test, vet, format, build ./jnlp2html5
make release              # cross-builds into dist/
make packages             # deb/rpm/apk/ipk into dist/packages/
```

Continuous integration (`.github/workflows/ci.yml`) runs formatting,
vet, tests, and a build on every push and pull request. Releases are
built by `.github/workflows/release.yml`: pushing a `v*` tag builds all
binaries and packages, generates `checksums.txt`, and attaches them to
a GitHub release. The workflow can also be run manually from the
Actions tab; manual runs upload workflow artifacts only and do not
create a release.

Guidelines for contributors and coding agents, including operational
constraints for testing against real hardware, are in
[AGENTS.md](AGENTS.md).

## License

GPL-3.0-or-later. See [LICENSE](LICENSE).
