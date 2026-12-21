package routerstore

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// delayProxy is a TCP proxy that holds every server→client chunk for d before
// forwarding it, in order: a slow, bufferbloated return path. Client→server is
// untouched, so the client's PING leaves at once and its ack comes back d late.
func delayProxy(t *testing.T, target string, d time.Duration) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			up, err := net.Dial("tcp", target)
			if err != nil {
				_ = c.Close()
				continue
			}
			t.Cleanup(func() { _ = c.Close(); _ = up.Close() })
			go func() { _, _ = io.Copy(up, c); _ = up.Close() }()
			type chunk struct {
				b  []byte
				at time.Time
			}
			q := make(chan chunk, 1024)
			go func() {
				defer close(q)
				buf := make([]byte, 32<<10)
				for {
					n, err := up.Read(buf)
					if n > 0 {
						q <- chunk{append([]byte(nil), buf[:n]...), time.Now().Add(d)}
					}
					if err != nil {
						return
					}
				}
			}()
			go func() {
				for ch := range q {
					time.Sleep(time.Until(ch.at))
					if _, err := c.Write(ch.b); err != nil {
						return
					}
				}
				_ = c.Close()
			}()
		}
	}()
	return ln.Addr().String()
}

// A healthy connection whose PING ack is slow (3 s here) is not a dead one. The
// handler is mid-response and silent for longer than SendPingTimeout, so the
// transport pings; the return path adds 3 s. A 2 s ack deadline tears the
// connection down mid-response ("http2: client connection lost"); a realistic
// one waits and the response completes. This is the M1 relay failure of 2026-12-21.
func TestPooledSlowPingAckKeepsHealthyConnection(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		time.Sleep(6 * time.Second) // a big ListTasks being computed
		_, _ = w.Write([]byte("big-answer"))
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	t.Setenv(EnvSPKIPin, spkiPin(srv.Certificate()))
	trusted := srv.Client().Transport.(*http.Transport).TLSClientConfig
	addr := delayProxy(t, srv.Listener.Addr().String(), 3*time.Second)

	c, err := relayReadClient("https://"+addr, trusted)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Get("https://" + addr)
	if err != nil {
		t.Fatalf("slow ack on a healthy connection must not kill the request: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil || string(body) != "big-answer" || resp.ProtoMajor != 2 {
		t.Fatalf("body=%q err=%v proto=%s", body, err, resp.Proto)
	}
}
