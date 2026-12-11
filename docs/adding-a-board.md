# Adding a board driver

The core packages (`internal/session`, `internal/web`,
`internal/jnlp`) contain no board-specific code. A board is supported
by implementing `board.Driver` in `internal/boards/<id>/`. The AMI
driver in `internal/boards/ami/` is the reference implementation.

## Driver interface

```go
type Driver interface {
    Profile() Profile
    NewKVMClient(cfg *jnlp.Config) (core.KVMClient, error)
    NewFrameDecoder() core.FrameDecoder
    NewMediaBackend(cfg *jnlp.Config) core.MediaBackend
    NewWebLogin(host string) core.WebLogin
    DescribeControl(h core.ControlEvent, body []byte) string
}
```

`Profile` (in `internal/board/board.go`) carries the declarative part:

- `JNLPArgs` — launch descriptor argument names (`jnlp.ArgNames`).
  Empty fields use the AMI defaults; set only names that differ.
- `DefaultKVMPort`, `DefaultKVMSecure`, `DefaultWebSecurePort`,
  `DefaultWebSecure`, `DefaultSinglePort` — connection defaults for
  session-token sign-in, used by `Profile.TokenConfig(host, token)`.
- `LegacyTLS` — recorded for display in `-list-boards`. TLS settings
  themselves are configured at the driver's own dial sites. (AMI boards
  accept only TLS 1.2 with plain-RSA cipher suites and present a
  self-signed certificate; the AMI dial sites pin exactly that.)
- `Video`, `Media`, `WebLogin` — protocol identifiers shown by
  `-list-boards`.

## Implementation steps

1. Create `internal/boards/<id>/`. A typical layout, following the AMI
   driver:
   - `<id>.go` — `driver` type, `init()` registering it, `Profile()`,
     and adapters from wire types to `core` interfaces.
   - `transport/` (or a name appropriate to the protocol) — dial,
     handshake, and read loop. It produces reassembled frames and
     control events.
   - A protocol package for framing and constants, if applicable.
   - `codec.go` — video decoder implementing `core.FrameDecoder`.
   - `media*.go` — virtual media implementing `core.MediaBackend`.
   - `webui/` — web sign-in implementing `core.WebLogin`.

2. Implement `core.KVMClient`. The session layer relies on this
   contract:
   - `Run()` blocks until the connection ends or `Close()` is called.
   - `ValidatedChan()` is closed when the board accepts the video
     session. Media mounts wait for this signal.
   - `SetHandlers(onFrame, onControl)` receives reassembled frames;
     control messages are reported as
     `core.ControlEvent{Type, Size, Status}`.
   - Input methods take normalized values: mouse position as 0..1
     fractions, power as semantic `core.PowerCmd*` codes. Convert to
     wire values in the adapter.
   - `Close()` ends the session gracefully, sending the protocol's
     stop message if one exists. Do not test against hardware by
     killing the process (`kill -9`, `timeout -k`): abruptly closed
     sessions have left board KVM services unresponsive, requiring a
     board-side reset. Use the web UI logout or SIGINT.

3. Implement `core.FrameDecoder`:
   `DecodeFrame(wireFrame) bool` and
   `Frame() (rgb24 []byte, w, h int, ok bool)`.
   `internal/session` calls `DecodeFrame` for every frame, including
   when no client is connected. This is required for differential
   codecs and harmless for keyframe-only codecs, so decoders must not
   assume they can skip frames.

4. Implement `core.MediaBackend` (`Mount`, `Eject`, `EjectAll`,
   `Status`). Kinds are `"cdrom"`, `"hd"`, and `"fd"`. The backend is
   created from the same `*jnlp.Config` as the KVM client. If the board
   has no virtual media, return a backend whose `Mount` reports that
   media is unsupported.

5. Implement `core.WebLogin` if the board's web UI can create a
   session:
   - `Login(user, pass)` returns the session cookie (and CSRF token,
     if the board uses one). Wrap credential refusals in
     `core.ErrLoginRejected`; pass network errors through unchanged.
   - `FetchJNLP(cookie)` downloads a fresh launch descriptor. Wrap an
     expired-session response in `core.ErrWebSessionExpired`; the
     session layer stops reconnecting when it sees this error.
   - `HostPort()` returns the dial authority (`host:port`).
   If the board cannot issue sessions this way, `FetchJNLP` may return
   an error; descriptor upload and token sign-in remain available.

6. Register the driver. `init()` calls `board.Register(driver{})`;
   registering the same ID twice panics, since registration happens at
   startup. Add a blank import in `cmd/javawsviewer/main.go`:

   ```go
   // Board drivers register themselves from init(). Add new boards here.
   _ "javawsviewer/internal/boards/ami"
   _ "javawsviewer/internal/boards/<id>"
   ```

7. Implement `DescribeControl` for control messages that should appear
   in the log (power state, keyboard LEDs, and similar). Return `""`
   for messages that should not be logged. The session layer
   hex-dumps short unrecognized bodies and ignores header-only
   messages.

## When the core interfaces are not sufficient

Most protocol differences are contained in step 2–5 adapters. If a
board has a capability the contracts do not model — additional video
streams, audio, a serial console, input devices beyond keyboard and
mouse, or no descriptor-based launch at all — extend `internal/core`
with a board-neutral interface or method, and wire it through
`internal/session` and `internal/web` as needed. Keep vendor wire
types inside the driver; `core` carries normalized values only. This
is described in AGENTS.md.

## Testing

- Unit tests: decoder against captured frames, handshake and framing
  against recorded byte streams, media handling against in-memory
  images. The existing tests in `internal/boards/ami/` (for example
  `vmedia/*_test.go`, `webui/client_test.go`) show the fixture style.
  Tests must not require hardware or network access.
- `internal/session/session_test.go` runs the full generic stack
  against a fake driver. Extend it, or follow it, when a board needs
  new core behavior.
- `-demo` serves a synthetic screen and exercises the web UI without a
  board. With `-board <id>` it also wires the driver's sign-in
  factory, so the sign-in page remains testable.
- Hardware test: start with `-board <id> -serve :8080 -bmc <host>` (or
  `-jnlp` with a fresh descriptor), then check video, input, power,
  and media in the UI. End the session with logout. If the board's KVM
  service stops responding, it typically requires a reset from the
  board's own management interface.

## Checklist

- [ ] `go vet ./...` and `go test ./...` pass, including new tests
- [ ] `-list-boards` shows the board with correct defaults
- [ ] Sign-in by `-bmc`, by descriptor upload, and by session token
- [ ] Video updates without stale regions; resolution changes handled
- [ ] Keyboard, relative and absolute mouse, power status and control
- [ ] Media mount/eject, or a clear unsupported error
- [ ] Reconnect after a dropped connection; reconnect stops on an
      expired web session and on manual logout
- [ ] README supported-boards table updated
