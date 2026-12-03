# CheeseBoard phase 0: WebRTC pairing test

This prototype answers one question before any real CheeseBoard work: can a
web page on a phone (iPhone Safari above all) open an encrypted connection
straight to a PC on the same Wi-Fi, using only what is in a QR code, with no
server in between?

It covers pairing, encryption and the input logic. It does **not** move the
mouse or type anything on the PC. The PC program only prints what it would
have done.

- `server/`: the PC test program (Go, Pion WebRTC). Linux only for now.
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
UDP port 7380. If a firewall is on, open that port, for example with `ufw`:

```bash
sudo ufw allow 7380/udp
```

Options: `-ip 192.168.1.20` to choose the address, `-port 7380`, `-reset` to
make a new QR identity. The QR identity is saved in
`~/.config/cheeseboard-proto/identity.json`, so the same link keeps working
after a restart. The PIN changes every run. Ctrl+C quits.

To build it yourself instead, with Go 1.24 or newer:

```bash
cd prototypes/webrtc-qr/server && go build -o cheeseboard-proto .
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
6. **Latency.** Leave it connected a minute and note the RTT p50, p99 and
   ping loss shown on the page, near the router and further away.
7. If you can, repeat 1 in Chrome on Android and in Firefox.

To report a result, open "Log" at the bottom of the page, tap "Copy log", and
paste it along with the terminal output.

## Known limits

- Linux only. The Windows build waits for a Windows machine to test on.
- The comparison code and approval happen every time; remembering paired
  phones comes later.
- Safari is the main unknown: the trick of setting the page's own ICE
  credentials is what this test is for. If Safari rejects it, the fallback is
  to serve the page from the PC over HTTPS.
