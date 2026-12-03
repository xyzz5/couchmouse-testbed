// Command cheeseboard-proto is the phase 0 CheeseBoard prototype.
//
// It answers one question: can a web page in iOS Safari open an encrypted
// WebRTC connection to a PC using only what is in a QR code, with no
// signaling server? It pairs with a 6-digit comparison code and logs the
// input it receives. It does not move the mouse or type anything.
package main

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"math/big"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mdp/qrterminal/v3"
	"github.com/pion/ice/v4"
	"github.com/pion/webrtc/v4"
)

const (
	defaultPort = 7380
	defaultPage = "https://xyzz5.github.io/couchmouse-testbed/webrtc-qr/"
)

func main() {
	ipFlag := flag.String("ip", "", "LAN IPv4 address to listen on and advertise (default: detect)")
	port := flag.Int("port", defaultPort, "UDP port")
	wsPort := flag.Int("ws-port", defaultPort+1, "TCP port for the unencrypted WebSocket comparison mode (0 to turn it off)")
	page := flag.String("page", defaultPage, "URL of the test page")
	reset := flag.Bool("reset", false, "forget the saved QR identity and make a new one")
	autoApprove := flag.Bool("auto-approve", false, "approve pairing without asking (automated tests only)")
	anyNetwork := flag.Bool("any-network", false, "allow a non-private address (automated tests only)")
	flag.Parse()

	addr, err := chooseAddress(*ipFlag, *anyNetwork)
	if err != nil {
		fail(err)
	}

	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: addr.AsSlice(), Port: *port})
	if err != nil {
		fail(fmt.Errorf("listen on %s:%d: %w", addr, *port, err))
	}
	mux := ice.NewUDPMuxDefault(ice.UDPMuxParams{UDPConn: conn})

	qr, err := loadIdentity(*reset)
	if err != nil {
		fail(err)
	}
	pinCert, err := webrtc.CertificateFromPEM(pinModePEM)
	if err != nil {
		fail(err)
	}
	pin := fmt.Sprintf("%04d", randomInt(10000))

	link := fmt.Sprintf("%s#v=1&ip=%s&port=%d&u=%s&p=%s&fp=%s",
		*page, addr, *port, qr.Ufrag, qr.Pwd, qr.fingerprint)

	fmt.Println()
	fmt.Println("CheeseBoard phase 0 prototype")
	fmt.Println("Scan this QR code with the phone camera:")
	printQR(link)
	fmt.Println("Or open it directly:")
	fmt.Println(" ", link)
	fmt.Println()
	fmt.Printf("No camera? Open %s and enter\n", *page)
	fmt.Printf("  PC address: %s   Port: %d   PIN: %s\n\n", addr, *port, pin)
	b := newBoard(*autoApprove)
	if *wsPort != 0 {
		if err := serveWebSocketMode(b, addr, *wsPort); err != nil {
			fail(fmt.Errorf("WebSocket comparison mode: %w", err))
		}
		wsLink := fmt.Sprintf("http://%s:%d/", addr, *wsPort)
		fmt.Println("Latency comparison only: the same test over an unencrypted WebSocket.")
		fmt.Println("Scan this second code, or open", wsLink)
		printQR(wsLink)
		fmt.Println()
	}
	logf("listening on udp %s:%d (Ctrl+C to quit)", addr, *port)

	go b.readStdin()
	go b.runSlot(slotConfig{
		name: "QR", ufrag: qr.Ufrag, pwd: qr.Pwd, cert: qr.cert, mux: mux,
	})
	go b.runSlot(slotConfig{
		name: "PIN", ufrag: "cbpin" + pin, pwd: "cheeseboardpinmodepw" + pin, cert: pinCert, mux: mux,
	})
	select {}
}

func printQR(text string) {
	qrterminal.GenerateWithConfig(text, qrterminal.Config{
		Level: qrterminal.L, Writer: os.Stdout, HalfBlocks: true,
		BlackChar: qrterminal.BLACK_BLACK, WhiteChar: qrterminal.WHITE_WHITE,
		BlackWhiteChar: qrterminal.BLACK_WHITE, WhiteBlackChar: qrterminal.WHITE_BLACK,
		QuietZone: 2,
	})
}

// chooseAddress returns the address to listen on. CheeseBoard only runs on
// private networks, so public addresses are refused. Loopback is allowed for
// testing on the PC itself.
func chooseAddress(flagValue string, anyNetwork bool) (netip.Addr, error) {
	text := flagValue
	if text == "" {
		// Ask the OS which local address it would use for an outside host.
		// UDP "dial" sends nothing.
		c, err := net.Dial("udp4", "192.0.2.1:9")
		if err != nil {
			return netip.Addr{}, fmt.Errorf("could not detect a LAN address, pass -ip: %w", err)
		}
		text = c.LocalAddr().(*net.UDPAddr).IP.String()
		c.Close()
	}
	addr, err := netip.ParseAddr(text)
	if err != nil || !addr.Is4() {
		return netip.Addr{}, fmt.Errorf("%q is not an IPv4 address", text)
	}
	if !addr.IsPrivate() && !addr.IsLoopback() && !anyNetwork {
		return netip.Addr{}, fmt.Errorf("%s is not a private network address; CheeseBoard only runs on private networks", addr)
	}
	return addr, nil
}

// identity is what the QR code carries. It is saved so a phone that added the
// page to its Home Screen can reconnect after the prototype restarts.
type identity struct {
	Ufrag string `json:"ufrag"`
	Pwd   string `json:"pwd"`
	PEM   string `json:"pem"`

	cert        *webrtc.Certificate
	fingerprint string
}

func loadIdentity(reset bool) (*identity, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "cheeseboard-proto", "identity.json")

	var id identity
	if data, err := os.ReadFile(path); err == nil && !reset {
		if json.Unmarshal(data, &id) == nil {
			if cert, err := webrtc.CertificateFromPEM(id.PEM); err == nil && time.Until(cert.Expires()) > 24*time.Hour {
				id.cert = cert
			}
		}
	}
	if id.cert == nil {
		cert, err := webrtc.GenerateCertificate(mustKey())
		if err != nil {
			return nil, err
		}
		pem, err := cert.PEM()
		if err != nil {
			return nil, err
		}
		id = identity{Ufrag: randomHex(4), Pwd: randomHex(16), PEM: pem, cert: cert}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, err
		}
		data, _ := json.Marshal(id)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			return nil, err
		}
	}
	fp, err := sha256Fingerprint(id.cert)
	if err != nil {
		return nil, err
	}
	id.fingerprint = fp
	return &id, nil
}

func sha256Fingerprint(cert *webrtc.Certificate) (string, error) {
	fps, err := cert.GetFingerprints()
	if err != nil {
		return "", err
	}
	for _, fp := range fps {
		if fp.Algorithm == "sha-256" {
			return strings.ToLower(strings.ReplaceAll(fp.Value, ":", "")), nil
		}
	}
	return "", fmt.Errorf("certificate has no sha-256 fingerprint")
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func randomInt(max int64) int64 {
	n, err := rand.Int(rand.Reader, big.NewInt(max))
	if err != nil {
		panic(err)
	}
	return n.Int64()
}

var start = time.Now()

func logf(format string, args ...any) {
	fmt.Printf("[%7.2fs] %s\n", time.Since(start).Seconds(), fmt.Sprintf(format, args...))
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "error:", err)
	os.Exit(1)
}

// readStdin forwards typed lines to whichever pairing request is waiting.
func (b *board) readStdin() {
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		select {
		case b.answers <- strings.TrimSpace(strings.ToLower(scanner.Text())):
		default:
		}
	}
}
