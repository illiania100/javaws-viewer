# Contributor notes

javaws-viewer is a board-generic browser KVM console. Core packages
are board-independent; each board is a driver package implementing
`board.Driver`. The AMI MegaRAC driver (`internal/boards/ami/`) is the
reference implementation. The earlier single-board tree at
`~/jviewer-go-vmedia` is read-only reference material and must not be
edited as part of work in this repository.

## Layout

```
cmd/javawsviewer/main.go   flags, board selection, wiring
internal/core/             KVMClient, FrameDecoder, MediaBackend,
                           WebLogin, ControlEvent, PowerCmd*,
                           ErrLoginRejected, ErrWebSessionExpired.
                           This package must not import a board.
internal/board/            Driver, Profile, registry
internal/jnlp/             descriptor parsing; names come from Profile
internal/session/          connection lifecycle, reconnect, capture
internal/web/              HTTP server, frame hub, browser UI
internal/boards/<id>/      driver for one board; registers in init()
  boards/ami/                transport+ivtp, socvideo, vmedia,
                           webui; adapters in ami.go,
                           DescribeControl in describe.go
```

## Invariants

1. Every frame is decoded. `internal/session` calls `DecodeFrame`
   unconditionally and gates only JPEG encoding and publication on
   active subscribers. AMI SOC frames are differential; a skipped
   decode leaves permanently stale regions on screen.
2. Sessions against real hardware are ended gracefully. Killing the
   process (`kill -9`, `timeout -k`) has repeatedly left the test
   BMC's KVM service unresponsive. Use the web UI logout or SIGINT,
   both of which run `Session.Close` and the protocol stop exchange.
3. AMI launch tokens are single-use. The first successful video
   validation consumes the token; retries fail validation. Fetch a
   fresh descriptor before each live launch. `-bmc` sign-in does this
   automatically.
4. AMI wire details belong in the AMI driver: IVTP header (8 bytes,
   little-endian), handshake types 21 → 18 → 6, SOC header (86 bytes),
   IUSB authentication opcode `0xF2`. `core.PowerCmd*` values currently
   match the AMI wire values; keep the translation in the AMI adapter
   regardless.

## Conventions

- Go 1.21, standard library only; module `javawsviewer`.
- `gofmt`, `go vet ./...`, and `go test ./...` pass before a change is
  considered complete. Comments are used for non-obvious invariants,
  not narration.
- `internal/core` uses normalized values (mouse fractions in 0..1,
  semantic power commands). Vendor protocol types stop at the driver
  adapter.
- A new board is a new package under `internal/boards/<id>/`, a blank
  import in `cmd/javawsviewer/main.go`, and tests. Follow
  `docs/adding-a-board.md`. `internal/session/session_test.go`
  contains a fake driver for testing the generic stack.
- The web UI is `internal/web/index.html`: a single page, canvas-based
  MJPEG rendering, fullscreen overlay that hides after 2 seconds of
  pointer inactivity (revealed at the top edge, hidden while pointer
  lock is active). Icons are monochrome.
- Environment variables use the `JAVWS_` prefix. `JVIEWER_` names are
  accepted as fallbacks in `cmd` (`envFirst`); keep both working.
- Hardware quirks discovered during live testing are documented in the
  relevant driver or in `docs/adding-a-board.md`, not in core.

## Verification

```sh
gofmt -w cmd internal && go vet ./... && go test ./...
make build
./javawsviewer -list-boards
./javawsviewer -demo -serve :18199 &   # then request /api/info
```

Live hardware testing is opt-in. Prefer `-demo` and the fake-driver
tests unless a live run is specifically requested (see invariant 2).

Packaging uses nfpm (`packaging/nfpm.yaml`, `packaging/nfpm-ipk.yaml`,
`scripts/package.sh`). `make packages` builds deb/rpm/apk/ipk into
`dist/packages/`; architecture labels differ per format and are mapped
in the script. GitHub workflows live in `.github/workflows/` (CI on
push/PR; release on `v*` tags).
