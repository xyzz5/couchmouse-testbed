package main

import (
	"context"
	"embed"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"time"

	"github.com/coder/websocket"
)

// The WebSocket comparison mode exists only to measure WebRTC against the
// simpler alternative on the same network. The PC serves the page itself over
// plain HTTP, because an HTTPS page cannot open ws:// to a LAN address, and
// nothing is encrypted. It is not a design option for the real product.

//go:embed web
var webFiles embed.FS

func serveWebSocketMode(b *board, addr netip.Addr, port int) error {
	ln, err := net.Listen("tcp4", net.JoinHostPort(addr.String(), strconv.Itoa(port)))
	if err != nil {
		return err
	}
	host := net.JoinHostPort(addr.String(), strconv.Itoa(port))
	site, _ := fs.Sub(webFiles, "web")
	files := http.FileServer(http.FS(site))

	mux := http.NewServeMux()
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		// Accept checks that the Origin matches the Host.
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			logf("WS: refused a connection: %v", err)
			return
		}
		b.runWebSocket(conn)
	})
	mux.Handle("/", files)

	srv := &http.Server{
		ReadHeaderTimeout: 10 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Only answer to the address itself, so another website cannot
			// reach this server through a DNS name it controls.
			if r.Host != host {
				http.Error(w, "wrong host", http.StatusMisdirectedRequest)
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			mux.ServeHTTP(w, r)
		}),
	}
	go srv.Serve(ln)
	return nil
}

func (b *board) runWebSocket(conn *websocket.Conn) {
	conn.SetReadLimit(64 << 10)
	ctx, cancel := context.WithCancel(context.Background())
	s := &session{b: b, slot: "WS", done: make(chan struct{}), connected: true}
	write := func(typ websocket.MessageType, data []byte) error {
		wctx, wcancel := context.WithTimeout(ctx, 2*time.Second)
		defer wcancel()
		return conn.Write(wctx, typ, data)
	}
	s.sendText = func(text string) error { return write(websocket.MessageText, []byte(text)) }
	s.sendMotion = func(data []byte) error { return write(websocket.MessageBinary, data) }
	s.closeConn = func() {
		cancel()
		conn.Close(websocket.StatusNormalClosure, "")
	}
	logf("WS: connection open (unencrypted)")
	s.heardNow()
	go s.watch()

	for {
		typ, data, err := conn.Read(ctx)
		if err != nil {
			s.end("connection closed by phone")
			return
		}
		if typ == websocket.MessageText {
			s.onControl(data)
			continue
		}
		if len(data) == 0 {
			continue
		}
		// One stream carries everything, so route by message type.
		if data[0] < msgButtons {
			s.onMotion(data)
		} else {
			s.onInput(data)
		}
	}
}
