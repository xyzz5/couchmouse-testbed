package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/pion/ice/v4"
	"github.com/pion/webrtc/v4"
)

const (
	// After this much silence, held buttons and keys are released but the
	// session stays open. Safari can freeze a hidden page before it sends
	// anything, so the server cannot rely on a release message.
	releaseAfter = 500 * time.Millisecond
	// After this much silence, the session ends and the mouse slot is free.
	disconnectAfter = 5 * time.Second
	// Motion frames older than this (by the phone's clock, measured against
	// the newest frame seen) are dropped instead of injected late.
	maxMotionAge    = 150
	approvalTimeout = 90 * time.Second
)

// Message types. Keep in sync with web/app.js.
const (
	msgMove    = 0x01 // motion: seq u32, t u32 ms, dx i16 (1/16 px), dy i16, buttons u8
	msgScroll  = 0x02 // motion: seq u32, t u32 ms, dy i16 (120 per notch), dx i16
	msgPing    = 0x03 // motion: seq u32, t u32 ms
	msgPong    = 0x04 // motion: echo of a ping
	msgButtons = 0x10 // input: seq u32, buttons u8 (full state)
	msgText    = 0x11 // input: UTF-8 text
	msgKeys    = 0x12 // input: seq u32, modifiers u8, 6 HID key codes (full state)
)

func mustKey() *ecdsa.PrivateKey {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	return key
}

// board holds the single mouse slot shared by both pairing slots.
type board struct {
	mu          sync.Mutex
	active      *session
	answers     chan string
	autoApprove bool
}

func newBoard(autoApprove bool) *board {
	return &board{answers: make(chan string), autoApprove: autoApprove}
}

type slotConfig struct {
	name       string
	ufrag, pwd string
	cert       *webrtc.Certificate
	mux        ice.UDPMux
}

// runSlot keeps one waiting peer connection for a set of credentials and
// replaces it when its session ends.
func (b *board) runSlot(cfg slotConfig) {
	for {
		s, err := b.newSession(cfg)
		if err != nil {
			logf("%s slot: %v", cfg.name, err)
			time.Sleep(2 * time.Second)
			continue
		}
		<-s.done
		time.Sleep(200 * time.Millisecond)
	}
}

type session struct {
	b    *board
	slot string
	pc   *webrtc.PeerConnection // nil for a WebSocket session
	done chan struct{}
	once sync.Once

	// How this session reaches the phone. WebRTC sends control on its own
	// channel and pongs on the unordered one; WebSocket has one stream.
	mu         sync.Mutex
	sendText   func(string) error
	sendMotion func([]byte) error
	closeConn  func()
	name       string
	approved   bool
	confirm    bool
	ready      bool
	heard      time.Time
	// connected is set once a phone has reached this slot. Idle slots time
	// out and restart about every 30 s; that is not worth a log line.
	connected bool

	// Input state the server has applied, which is what it releases.
	buttons  byte
	mods     byte
	keys     [6]byte
	released bool
	moveSeq  uint32
	haveSeq  bool
	newestT  uint32
	fracX    float64
	fracY    float64
	pending  struct{ x, y, frames, scroll int }
	stats    struct{ pings, moves, outOfOrder, stale int }
}

// newSession creates a peer connection that waits for a phone. The phone is
// the offerer, but nothing is exchanged: the server builds the phone's offer
// from the agreed credentials, and the phone builds the server's answer from
// the QR code.
func (b *board) newSession(cfg slotConfig) (*session, error) {
	var se webrtc.SettingEngine
	se.SetLite(true)
	se.SetICECredentials(cfg.ufrag, cfg.pwd)
	se.SetICEUDPMux(cfg.mux)
	se.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
	se.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
	// The phone's certificate is not known in advance. The phone pins the
	// server's certificate; the comparison code covers the phone's.
	se.DisableCertificateFingerprintVerification(true)
	if err := se.SetAnsweringDTLSRole(webrtc.DTLSRoleServer); err != nil {
		return nil, err
	}
	api := webrtc.NewAPI(webrtc.WithSettingEngine(se))
	pc, err := api.NewPeerConnection(webrtc.Configuration{Certificates: []webrtc.Certificate{*cfg.cert}})
	if err != nil {
		return nil, err
	}
	s := &session{b: b, slot: cfg.name, pc: pc, done: make(chan struct{}), closeConn: func() { pc.Close() }}

	pc.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		switch state {
		case webrtc.PeerConnectionStateConnected:
			s.mu.Lock()
			s.connected = true
			s.mu.Unlock()
			logf("%s: encrypted connection open (DTLS)", s.slot)
		case webrtc.PeerConnectionStateFailed, webrtc.PeerConnectionStateClosed, webrtc.PeerConnectionStateDisconnected:
			s.end("connection " + state.String())
		}
	})
	pc.OnDataChannel(func(dc *webrtc.DataChannel) {
		switch dc.Label() {
		case "control":
			s.mu.Lock()
			s.sendText = dc.SendText
			s.mu.Unlock()
			dc.OnOpen(func() { s.heardNow() })
			dc.OnMessage(func(m webrtc.DataChannelMessage) { s.onControl(m.Data) })
		case "motion":
			s.mu.Lock()
			s.sendMotion = dc.Send
			s.mu.Unlock()
			dc.OnMessage(func(m webrtc.DataChannelMessage) { s.onMotion(m.Data) })
		case "input":
			dc.OnMessage(func(m webrtc.DataChannelMessage) { s.onInput(m.Data) })
		default:
			logf("%s: ignoring unknown channel %q", s.slot, dc.Label())
		}
	})

	offer := webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: phoneOffer(cfg.ufrag, cfg.pwd)}
	if err := pc.SetRemoteDescription(offer); err != nil {
		pc.Close()
		return nil, fmt.Errorf("remote description: %w", err)
	}
	answer, err := pc.CreateAnswer(nil)
	if err != nil {
		pc.Close()
		return nil, err
	}
	if err := pc.SetLocalDescription(answer); err != nil {
		pc.Close()
		return nil, err
	}
	go s.watch()
	return s, nil
}

// phoneOffer is the offer the phone would have sent. The phone sets its own
// ICE username and password to the server's, which is how the server knows
// them without signaling. Its certificate fingerprint is a placeholder.
func phoneOffer(ufrag, pwd string) string {
	placeholder := strings.TrimSuffix(strings.Repeat("00:", 32), ":")
	return strings.Join([]string{
		"v=0",
		"o=- 0 0 IN IP4 0.0.0.0",
		"s=-",
		"t=0 0",
		"a=group:BUNDLE 0",
		"m=application 9 UDP/DTLS/SCTP webrtc-datachannel",
		"c=IN IP4 0.0.0.0",
		"a=mid:0",
		"a=ice-ufrag:" + ufrag,
		"a=ice-pwd:" + pwd,
		"a=fingerprint:sha-256 " + placeholder,
		"a=setup:actpass",
		"a=sctp-port:5000",
		"a=max-message-size:262144",
		"",
	}, "\r\n")
}

func (s *session) heardNow() {
	s.mu.Lock()
	s.heard = time.Now()
	s.released = false
	s.mu.Unlock()
}

func (s *session) sendControl(v any) {
	s.mu.Lock()
	send := s.sendText
	s.mu.Unlock()
	if send == nil {
		return
	}
	data, _ := json.Marshal(v)
	_ = send(string(data))
}

// comparisonCode must match web/app.js: SHA-256 over a label, the server's
// certificate fingerprint and the phone's, first 4 bytes mod 1,000,000.
func (s *session) comparisonCode() (string, error) {
	if s.pc == nil {
		return "", nil // WebSocket: no certificates, so nothing to compare
	}
	sctp := s.pc.SCTP()
	if sctp == nil {
		return "", fmt.Errorf("no SCTP transport")
	}
	remote := sctp.Transport().GetRemoteCertificate()
	if len(remote) == 0 {
		return "", fmt.Errorf("phone certificate not available")
	}
	phoneFP := sha256.Sum256(remote)
	certs := s.pc.GetConfiguration().Certificates
	if len(certs) == 0 {
		return "", fmt.Errorf("no server certificate")
	}
	serverHex, err := sha256Fingerprint(&certs[0])
	if err != nil {
		return "", err
	}
	serverFP, _ := hex.DecodeString(serverHex)
	h := sha256.New()
	h.Write([]byte("cheeseboard-compare-v1"))
	h.Write(serverFP)
	h.Write(phoneFP[:])
	sum := h.Sum(nil)
	return fmt.Sprintf("%06d", binary.BigEndian.Uint32(sum[:4])%1000000), nil
}

func (s *session) onControl(data []byte) {
	s.heardNow()
	var msg struct {
		T    string `json:"t"`
		Name string `json:"name"`
	}
	if json.Unmarshal(data, &msg) != nil {
		return
	}
	switch msg.T {
	case "hello":
		s.onHello(msg.Name)
	case "confirm":
		s.mu.Lock()
		s.confirm = true
		s.mu.Unlock()
		if s.pc == nil {
			logf("%s: phone confirmed", s.slot)
		} else {
			logf("%s: phone says the codes match", s.slot)
		}
		s.maybeReady()
	case "bye":
		s.end("phone disconnected")
	}
}

func (s *session) onHello(name string) {
	if len(name) > 60 {
		name = name[:60]
	}
	s.mu.Lock()
	s.name = name
	s.mu.Unlock()

	b := s.b
	b.mu.Lock()
	if b.active != nil && b.active != s {
		owner := b.active.name
		b.mu.Unlock()
		logf("%s: refused %q, mouse in use by %q", s.slot, name, owner)
		s.sendControl(map[string]string{"t": "error", "code": "mouse_in_use", "msg": "Mouse in use by " + owner})
		time.AfterFunc(500*time.Millisecond, func() { s.end("refused") })
		return
	}
	b.active = s
	b.mu.Unlock()

	code, err := s.comparisonCode()
	if err != nil {
		logf("%s: %v", s.slot, err)
		s.end("no comparison code")
		return
	}
	s.sendControl(map[string]string{"t": "awaiting-approval"})
	go s.askApproval(name, code)
}

func (s *session) askApproval(name, code string) {
	fmt.Println()
	logf("%s: pairing request from %q", s.slot, name)
	if code != "" {
		fmt.Printf("    The phone should show the code  %s %s\n", code[:3], code[3:])
	} else {
		fmt.Println("    Unencrypted WebSocket comparison mode: there is no code to compare.")
	}
	if s.b.autoApprove {
		fmt.Println("    Approved automatically (-auto-approve).")
		s.approve(true)
		return
	}
	if code != "" {
		fmt.Print("    Approve if it matches. Type y or n and press Enter: ")
	} else {
		fmt.Print("    Approve? Type y or n and press Enter: ")
	}
	timeout := time.After(approvalTimeout)
	for {
		select {
		case answer := <-s.b.answers:
			switch answer {
			case "y", "yes":
				s.approve(true)
				return
			case "n", "no":
				s.approve(false)
				return
			default:
				fmt.Print("    Type y or n: ")
			}
		case <-timeout:
			fmt.Println()
			s.approve(false)
			return
		case <-s.done:
			fmt.Println()
			return
		}
	}
}

func (s *session) approve(ok bool) {
	if !ok {
		logf("%s: pairing denied", s.slot)
		s.sendControl(map[string]string{"t": "error", "code": "denied", "msg": "The PC denied pairing"})
		time.AfterFunc(500*time.Millisecond, func() { s.end("denied") })
		return
	}
	s.mu.Lock()
	s.approved = true
	s.mu.Unlock()
	logf("%s: approved on the PC", s.slot)
	s.sendControl(map[string]string{"t": "approved"})
	s.maybeReady()
}

func (s *session) maybeReady() {
	s.mu.Lock()
	ready := s.approved && s.confirm && !s.ready
	if ready {
		s.ready = true
	}
	s.mu.Unlock()
	if ready {
		logf("%s: paired with both confirmations; input enabled", s.slot)
		s.sendControl(map[string]string{"t": "ready"})
	}
}

func (s *session) onMotion(data []byte) {
	if len(data) < 9 {
		return
	}
	s.heardNow()
	switch data[0] {
	case msgPing:
		s.mu.Lock()
		s.stats.pings++
		send := s.sendMotion
		s.mu.Unlock()
		if send != nil {
			pong := append([]byte{msgPong}, data[1:9]...)
			_ = send(pong)
		}
	case msgMove:
		if len(data) < 14 {
			return
		}
		seq := binary.LittleEndian.Uint32(data[1:5])
		t := binary.LittleEndian.Uint32(data[5:9])
		dx := int16(binary.LittleEndian.Uint16(data[9:11]))
		dy := int16(binary.LittleEndian.Uint16(data[11:13]))
		buttons := data[13]
		s.mu.Lock()
		defer s.mu.Unlock()
		if !s.ready {
			return
		}
		// Unordered channel: an older frame arriving late is dropped.
		if s.haveSeq && int32(seq-s.moveSeq) <= 0 {
			s.stats.outOfOrder++
			return
		}
		s.moveSeq, s.haveSeq = seq, true
		if int32(t-s.newestT) > 0 {
			s.newestT = t
		} else if s.newestT-t > maxMotionAge {
			s.stats.stale++
			return
		}
		// Motion carries the button state, so a press that is still in
		// flight on the reliable channel is applied before this movement.
		if buttons != s.buttons {
			s.applyButtonsLocked(buttons, "from a motion frame")
		}
		s.fracX += float64(dx) / 16
		s.fracY += float64(dy) / 16
		ix, iy := int(s.fracX), int(s.fracY)
		s.fracX -= float64(ix)
		s.fracY -= float64(iy)
		s.pending.x += ix
		s.pending.y += iy
		s.pending.frames++
		s.stats.moves++
	case msgScroll:
		if len(data) < 13 {
			return
		}
		dy := int16(binary.LittleEndian.Uint16(data[9:11]))
		s.mu.Lock()
		if s.ready {
			s.pending.scroll += int(dy)
		}
		s.mu.Unlock()
	}
}

func (s *session) onInput(data []byte) {
	if len(data) < 1 {
		return
	}
	s.heardNow()
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.ready {
		return
	}
	switch data[0] {
	case msgButtons:
		if len(data) >= 6 && data[5] != s.buttons {
			s.applyButtonsLocked(data[5], "")
		}
	case msgText:
		s.flushMotionLocked()
		logf("text: %q", string(data[1:]))
	case msgKeys:
		if len(data) < 12 {
			return
		}
		var next [6]byte
		copy(next[:], data[6:12])
		s.applyKeysLocked(data[5], next)
	}
}

var buttonNames = []string{"left", "right", "middle"}

func (s *session) applyButtonsLocked(next byte, how string) {
	s.flushMotionLocked()
	for i, name := range buttonNames {
		bit := byte(1) << i
		if next&bit != s.buttons&bit {
			state := "up"
			if next&bit != 0 {
				state = "down"
			}
			suffix := ""
			if how != "" {
				suffix = " (" + how + ")"
			}
			logf("button %s %s%s", name, state, suffix)
		}
	}
	s.buttons = next
}

var keyNames = map[byte]string{0x28: "Enter", 0x2a: "Backspace", 0x2b: "Tab", 0x29: "Escape",
	0x4f: "Right", 0x50: "Left", 0x51: "Down", 0x52: "Up"}

func keyName(k byte) string {
	if n, ok := keyNames[k]; ok {
		return n
	}
	return fmt.Sprintf("0x%02x", k)
}

func (s *session) applyKeysLocked(mods byte, next [6]byte) {
	s.flushMotionLocked()
	has := func(set [6]byte, k byte) bool {
		for _, v := range set {
			if v == k {
				return true
			}
		}
		return false
	}
	for _, k := range next {
		if k != 0 && !has(s.keys, k) {
			logf("key %s down", keyName(k))
		}
	}
	for _, k := range s.keys {
		if k != 0 && !has(next, k) {
			logf("key %s up", keyName(k))
		}
	}
	if mods != s.mods {
		logf("modifiers 0x%02x", mods)
	}
	s.mods, s.keys = mods, next
}

// flushMotionLocked prints the movement gathered since the last line, so the
// log shows what would have been injected without a line per frame.
func (s *session) flushMotionLocked() {
	p := &s.pending
	if p.frames > 0 && (p.x != 0 || p.y != 0) {
		logf("move %+d,%+d px (%d frames)%s", p.x, p.y, p.frames, buttonSuffix(s.buttons))
	}
	if p.scroll != 0 {
		logf("scroll %+d (%.1f notches)", p.scroll, float64(p.scroll)/120)
	}
	*p = struct{ x, y, frames, scroll int }{}
}

func buttonSuffix(b byte) string {
	var held []string
	for i, name := range buttonNames {
		if b&(1<<i) != 0 {
			held = append(held, name)
		}
	}
	if len(held) == 0 {
		return ""
	}
	return " holding " + strings.Join(held, "+")
}

// releaseLocked lets go of everything the server applied.
func (s *session) releaseLocked(reason string) {
	s.flushMotionLocked()
	if s.buttons == 0 && s.mods == 0 && s.keys == ([6]byte{}) {
		return
	}
	logf("released all held input: %s", reason)
	s.buttons, s.mods, s.keys = 0, 0, [6]byte{}
}

func (s *session) watch() {
	flush := time.NewTicker(250 * time.Millisecond)
	stats := time.NewTicker(5 * time.Second)
	defer flush.Stop()
	defer stats.Stop()
	for {
		select {
		case <-s.done:
			return
		case <-flush.C:
			s.mu.Lock()
			s.flushMotionLocked()
			silent := time.Since(s.heard)
			heard := !s.heard.IsZero()
			if heard && s.ready && silent > releaseAfter && !s.released {
				s.releaseLocked("no traffic for 500 ms")
				s.released = true
			}
			s.mu.Unlock()
			if heard && silent > disconnectAfter {
				s.end("no traffic for 5 s")
				return
			}
		case <-stats.C:
			s.mu.Lock()
			st := s.stats
			s.stats.pings, s.stats.moves = 0, 0
			ready := s.ready
			s.mu.Unlock()
			if ready {
				logf("stats: %.0f keep-alives/s, %.0f motion frames/s, %d out of order, %d stale (totals)",
					float64(st.pings)/5, float64(st.moves)/5, st.outOfOrder, st.stale)
			}
		}
	}
}

func (s *session) end(reason string) {
	s.once.Do(func() {
		s.mu.Lock()
		s.releaseLocked("session ended")
		name, connected := s.name, s.connected
		s.mu.Unlock()
		b := s.b
		b.mu.Lock()
		if b.active == s {
			b.active = nil
		}
		b.mu.Unlock()
		if connected {
			logf("%s: session ended (%s)%s", s.slot, reason, nameSuffix(name))
		}
		close(s.done)
		go s.closeConn()
	})
}

func nameSuffix(name string) string {
	if name == "" {
		return ""
	}
	return ", " + name
}
