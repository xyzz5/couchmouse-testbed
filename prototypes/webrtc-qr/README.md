# CheeseBoard phase 0: WebRTC pairing test

This prototype answers one question before any real CheeseBoard work: can a
web page on a phone (iPhone Safari above all) open an encrypted connection
straight to a PC on the same Wi-Fi, using only what is in a QR code, with no
server in between?

It covers pairing, encryption and the input logic. It does **not** move the
mouse or type anything on the PC. The PC program only prints what it would
have done.

- `*.go`: the PC test program (Go, Pion WebRTC). Linux only for now.
- `web/`: the phone page, published to GitHub Pages.

## How it connects

1. The PC program prints a QR code. The link holds the PC's address, a UDP
   port, an ICE username and password, and the SHA-256 fingerprint of the
   PC's certificate. It is in the `#fragment`, so the browser never sends it
   to GitHub.
2. The page creates a WebRTC offer, replaces its own ICE username and
   password with the PC's, and builds the PC's answer itself from the QR data.
   The PC runs ICE-lite with those same fixed credentials, so nothing has to
   be exchanged first.
3. DTLS checks the PC's certificate against the fingerprint from the QR code.
   That is the encryption, and it is pinned: a fake PC would fail here.
4. Both sides show a 6-digit **comparison code** made from both certificates.
   You confirm it on the phone and approve it on the PC (type `y`). Input is
   ignored until both have happened.

**PIN mode** (no camera): the page asks for the PC's address and a 4-digit
PIN. Every PC uses the same public PIN-mode certificate, so the PIN only lets
the connection start; the comparison code is what proves nobody is in the
middle.

The phone opens three data channels:

| Channel | Delivery | Carries |
| --- | --- | --- |
| `control` | reliable | JSON: hello, confirm, approval, errors |
| `input` | reliable, ordered | button changes, text, key presses |
| `motion` | unordered, no retransmits | movement, scroll, 20 ms keep-alive pings |

Movement frames also carry the button state, so a click that is still in
flight on the reliable channel is applied before the movement after it. Late
movement frames are dropped. After 500 ms of silence the PC releases anything
held; after 5 s it ends the session and frees the mouse for another phone.

## Running it on Linux

Download the program from the test page's site:

```bash
curl -fLO https://xyzz5.github.io/couchmouse-testbed/webrtc-qr/bin/cheeseboard-proto-linux-amd64
```

```bash
chmod +x cheeseboard-proto-linux-amd64
```

```bash
./cheeseboard-proto-linux-amd64
```

(On an ARM board, use `cheeseboard-proto-linux-arm64`.)

It picks your LAN address, refuses to run on a public address, and listens on
UDP port 7380. Fedora Workstation's default firewall zone already allows it.
On other setups, open it for this session only (firewalld, as on Fedora;
undo with `--remove-port`):

```bash
sudo firewall-cmd --add-port=7380/udp --add-port=7381/tcp
```

Options: `-ip 192.168.1.20` to choose the address, `-port 7380`, `-reset` to
make a new QR identity. The QR identity is saved in
`~/.config/cheeseboard-proto/identity.json`, so the same link keeps working
after a restart. The PIN changes every run. Ctrl+C quits.

To build it yourself instead, with Go 1.24 or newer:

```bash
cd prototypes/webrtc-qr && go build -o cheeseboard-proto .
```

## What to test

Put the phone on the same Wi-Fi as the PC, not a guest network.

1. **iPhone Safari, QR code.** Scan with the Camera app, open the link, tap
   Connect. Check the code matches the terminal, tap "Codes match", type `y`
   on the PC. Then try moving, tapping, two-finger scroll, two-finger tap
   (right click), the Left/Right buttons, holding Left while dragging, and the
   text box (letters, emoji, Backspace, Enter, dictation, autocorrect).
2. **Add to Home Screen.** Share > Add to Home Screen, open it from there,
   tap "Reconnect to last PC". Restart the PC program and reconnect again.
3. **PIN mode.** Open the page without the QR link and enter address and PIN.
4. **Silence.** While holding Left, switch apps or lock the phone. The PC
   should log "released all held input" within about half a second, and end
   the session after 5 s.
5. **Two phones.** Connect a second device while the first is paired. It
   should be told the mouse is in use.
6. **Latency.** See the WebRTC vs WebSocket comparison below.
7. If you can, repeat 1 in Chrome on Android and in Firefox.

To report a result, open "Log" at the bottom of the page, tap "Copy log", and
paste it along with the terminal output.

## WebRTC vs WebSocket latency comparison

The PC program also serves the same page over plain HTTP on TCP port 7381,
with a WebSocket instead of WebRTC. It prints a second QR code for it. This
mode is **unencrypted and only for measuring**: it shows whether WebRTC is
actually faster than the simpler alternative, which is what Poggecci's
CheeseBoard uses. Both modes send the same 50 pings a second along the path
movement takes, and the page shows the last 30 seconds:
p50, p99, the worst round trip, ping loss and how many took over 50 ms.

The firewall command above opens this port too.

For each place you test (next to the router, then somewhere with weak
signal):

1. Connect with WebRTC (first QR code). Tap "Reset stats", wait 30 s
   without touching anything, tap "Copy result" and save the line.
2. Tap "Reset stats" again, move the cursor constantly for 30 s, copy the
   result again.
3. Disconnect, scan the second QR code (WebSocket) and repeat 1 and 2.

Run them back to back so the network is the same. On the HTTP page, "Copy
result" may not reach the clipboard because the page is not secure; the
result line is also in the log. `-ws-port 0` turns this mode off.

What to look for: under no loss both should look about the same. WebRTC's
unordered channel should only pull ahead when packets get lost, where TCP
holds every later message back until the lost one is resent. That shows up
in p99, the worst case and the "over 50 ms" count, not in p50.

## Known limits

- Linux only. The Windows build waits for a Windows machine to test on.
- The comparison code and approval happen every time; remembering paired
  phones comes later.
- Safari is the main unknown: the trick of setting the page's own ICE
  credentials is what this test is for. If Safari rejects it, the fallback is
  to serve the page from the PC over HTTPS.
