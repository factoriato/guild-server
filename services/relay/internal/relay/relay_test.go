package relay

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"io"
	"log/slog"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/factoriato/guild-server/internal/tokens"
)

type fakeSink struct {
	mu     sync.Mutex
	events []Event
	stats  []Stat
}

func (f *fakeSink) Event(_ context.Context, e Event) {
	f.mu.Lock()
	f.events = append(f.events, e)
	f.mu.Unlock()
}

func (f *fakeSink) Report(_ context.Context, s []Stat) {
	f.mu.Lock()
	f.stats = append(f.stats, s...)
	f.mu.Unlock()
}

func (f *fakeSink) has(typ, player string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, e := range f.events {
		if e.Type == typ && e.PlayerID == player {
			return true
		}
	}
	return false
}

type harness struct {
	t    *testing.T
	srv  *Server
	addr *net.UDPAddr
	priv ed25519.PrivateKey
	sink *fakeSink
}

func newHarness(t *testing.T) *harness {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	sink := &fakeSink{}
	keys := func(_ context.Context, kid string) (ed25519.PublicKey, error) {
		if kid == "k" {
			return pub, nil
		}
		return nil, tokens.ErrInvalid
	}
	srv := New(conn, keys, sink, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ctx, cancel := context.WithCancel(context.Background())
	go srv.Serve(ctx)
	t.Cleanup(func() { cancel(); conn.Close() })
	return &harness{t: t, srv: srv, addr: conn.LocalAddr().(*net.UDPAddr), priv: priv, sink: sink}
}

func (h *harness) token(lobby, player string, slot int, org string) string {
	now := time.Now()
	tok, err := tokens.Sign("k", h.priv, tokens.Claims{Sub: player, Org: org, Game: "gam_a", Env: "env_a", Aud: tokens.AudRelay,
		Iat: now.Unix(), Exp: now.Add(time.Minute).Unix(), Lobby: lobby, Slot: &slot})
	if err != nil {
		h.t.Fatal(err)
	}
	return tok
}

type client struct {
	t    *testing.T
	conn *net.UDPConn
	slot byte
	seq  uint32
}

func (h *harness) dial() *client {
	c, err := net.DialUDP("udp", nil, h.addr)
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { c.Close() })
	return &client{t: h.t, conn: c, slot: NoSlot}
}

func (c *client) send(typ, to byte, body []byte) {
	c.seq++
	if _, err := c.conn.Write(Encode(Header{Type: typ, From: c.slot, To: to, Seq: c.seq}, body)); err != nil {
		c.t.Fatal(err)
	}
}

// next reads packets until one of the wanted type arrives (skipping relay PINGs).
func (c *client) next(want byte) (Header, []byte) {
	c.t.Helper()
	buf := make([]byte, 2048)
	deadline := time.Now().Add(3 * time.Second)
	for {
		_ = c.conn.SetReadDeadline(deadline)
		n, err := c.conn.Read(buf)
		if err != nil {
			c.t.Fatalf("waiting for packet type 0x%02x: %v", want, err)
		}
		h, body, err := Decode(buf[:n])
		if err != nil {
			continue
		}
		if h.Type == TypePing && want != TypePing {
			// Answer the relay's keepalive like an SDK does.
			c.conn.Write(Encode(Header{Type: TypePong, From: c.slot, To: Broadcast}, body))
			continue
		}
		if h.Type == want {
			return h, append([]byte(nil), body...)
		}
	}
}

func (c *client) bind(tok string) []byte {
	c.send(TypeBind, Broadcast, []byte(tok))
	_, body := c.next(TypeBound)
	c.slot = body[0]
	return body
}

// Two clients bind, exchange data both ways, and the session survives the
// host leaving (M2 check: 2-client relay test).
func TestTwoClientsRelayAndHostMigration(t *testing.T) {
	h := newHarness(t)
	host, guest := h.dial(), h.dial()

	b := host.bind(h.token("lob_1", "p_00000001", 0, "org_a"))
	if b[0] != 0 || b[1] != 0 {
		t.Fatalf("host bound as slot %d with host %d", b[0], b[1])
	}
	b = guest.bind(h.token("lob_1", "p_00000002", 1, "org_a"))
	if b[0] != 1 || b[1] != 0 || b[2] != 2 {
		t.Fatalf("guest BOUND body = %v", b)
	}
	if _, body := host.next(TypePeerJoined); body[0] != 1 {
		t.Fatalf("host should see slot 1 join, got %v", body)
	}

	guest.send(TypeData, 0, []byte("input:jump"))
	if hdr, body := host.next(TypeData); string(body) != "input:jump" || hdr.From != 1 {
		t.Fatalf("host got %q from %d", body, hdr.From)
	}
	host.send(TypeData, Broadcast, []byte("state:tick=42"))
	if _, body := guest.next(TypeData); string(body) != "state:tick=42" {
		t.Fatalf("guest got %q", body)
	}

	// A packet claiming another slot from the guest's address is dropped.
	guest.conn.Write(Encode(Header{Type: TypeData, From: 0, To: 1}, []byte("spoof")))
	guest.send(TypeData, 0, []byte("real"))
	if _, body := host.next(TypeData); string(body) != "real" {
		t.Fatalf("spoofed packet was forwarded: %q", body)
	}

	// Client RTT probe is echoed.
	ts := make([]byte, 8)
	binary.LittleEndian.PutUint64(ts, 12345)
	guest.send(TypePing, Broadcast, ts)
	if _, body := guest.next(TypePong); binary.LittleEndian.Uint64(body) != 12345 {
		t.Fatal("PING body not echoed")
	}

	// Host leaves: slot 1 becomes host, Squire hears about it.
	host.send(TypeLeave, Broadcast, nil)
	if _, body := guest.next(TypePeerLeft); body[0] != 0 {
		t.Fatalf("PEER_LEFT for %v", body)
	}
	if _, body := guest.next(TypeHostChanged); body[0] != 1 {
		t.Fatalf("HOST_CHANGED to %v", body)
	}
	waitFor(t, func() bool {
		return h.sink.has("host_changed", "p_00000002") && h.sink.has("member_left", "p_00000001")
	})

	// Telemetry counts bytes per member.
	stats := h.srv.Stats()
	if len(stats) != 1 || stats[0].PlayerID != "p_00000002" || stats[0].BytesIn == 0 {
		t.Fatalf("stats = %+v", stats)
	}
}

func TestBadTokensAreRefused(t *testing.T) {
	h := newHarness(t)
	c := h.dial()
	c.send(TypeBind, Broadcast, []byte("not-a-token"))
	if _, body := c.next(TypeError); string(body) != ErrBadToken {
		t.Fatalf("got %q", body)
	}
	// Data before binding.
	c.send(TypeData, 0, []byte("x"))
	if _, body := c.next(TypeError); string(body) != ErrNotBound {
		t.Fatalf("got %q", body)
	}
	// A token for the same lobby ID in another org can't join the session.
	a := h.dial()
	a.bind(h.token("lob_x", "p_0000000a", 0, "org_a"))
	other := h.dial()
	other.send(TypeBind, Broadcast, []byte(h.token("lob_x", "p_0000000b", 1, "org_b")))
	if _, body := other.next(TypeError); string(body) != ErrBadToken {
		t.Fatalf("cross-org bind: got %q", body)
	}
	// Another player can't take an occupied slot.
	thief := h.dial()
	thief.send(TypeBind, Broadcast, []byte(h.token("lob_x", "p_0000000c", 0, "org_a")))
	if _, body := thief.next(TypeError); string(body) != ErrSessionFull {
		t.Fatalf("slot theft: got %q", body)
	}
}

func TestKickAndEnd(t *testing.T) {
	h := newHarness(t)
	a, b := h.dial(), h.dial()
	a.bind(h.token("lob_k", "p_000000a1", 0, "org_a"))
	b.bind(h.token("lob_k", "p_000000b1", 1, "org_a"))
	if !h.srv.Kick(context.Background(), "lob_k", 1) {
		t.Fatal("kick failed")
	}
	if _, body := b.next(TypeError); string(body) != ErrKicked {
		t.Fatalf("kicked member got %q", body)
	}
	if !h.srv.End("lob_k") {
		t.Fatal("end failed")
	}
	if _, body := a.next(TypeError); string(body) != ErrSessionEnded {
		t.Fatalf("got %q", body)
	}
	if s, m := h.srv.Sessions(); s != 0 || m != 0 {
		t.Fatalf("sessions left: %d/%d", s, m)
	}
}

func TestLossFromSequenceGaps(t *testing.T) {
	m := &member{}
	for _, seq := range []uint32{1, 2, 4, 5, 6, 8, 9, 10} { // 3 and 7 missing
		m.trackSeq(seq)
	}
	if got := m.lossPct(); got < 19.9 || got > 20.1 {
		t.Fatalf("loss = %.1f%%, want 20%%", got)
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met in time")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
