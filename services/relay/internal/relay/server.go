package relay

import (
	"context"
	"encoding/binary"
	"errors"
	"log/slog"
	"net"
	"sort"
	"sync"
	"time"

	"github.com/factoriato/guild-server/internal/tokens"
)

// Timing (TECH_SPEC §11).
const (
	PingInterval   = time.Second
	MemberTimeout  = 5 * time.Second
	ReportInterval = 10 * time.Second
	PacketsPerSec  = 200
)

// Scope of a session, from the bind token.
type Scope struct{ Org, Game, Env string }

// Event is something Squire must know (host migration, departures).
type Event struct {
	Scope    Scope
	Lobby    string
	Type     string // host_changed | member_left | member_timeout
	PlayerID string
}

// Stat is one member's telemetry since the last report.
type Stat struct {
	Scope    Scope
	Lobby    string
	PlayerID string
	Slot     int
	RTTms    int
	LossPct  float32
	BytesIn  int64
	BytesOut int64
}

// Sink receives events and stats (Squire's internal API in production).
type Sink interface {
	Event(ctx context.Context, e Event)
	Report(ctx context.Context, stats []Stat)
}

type member struct {
	slot      int
	player    string
	addr      *net.UDPAddr
	lastSeen  time.Time
	bytesIn   int64
	bytesOut  int64
	rttMS     int
	minSeq    uint32
	maxSeq    uint32
	received  uint32
	sawSeq    bool
	windowSec int64
	windowN   int
	dropped   int64
}

type session struct {
	scope   Scope
	lobby   string
	host    int
	members map[int]*member
}

// Server is the relay.
type Server struct {
	conn   *net.UDPConn
	keys   tokens.KeyFunc
	sink   Sink
	log    *slog.Logger
	now    func() time.Time
	mu     sync.Mutex
	byLob  map[string]*session
	byAddr map[string]*session
}

// New returns a relay on an open UDP socket.
func New(conn *net.UDPConn, keys tokens.KeyFunc, sink Sink, log *slog.Logger) *Server {
	return &Server{conn: conn, keys: keys, sink: sink, log: log, now: time.Now, byLob: map[string]*session{}, byAddr: map[string]*session{}}
}

// Serve reads packets until ctx ends or the socket closes.
func (s *Server) Serve(ctx context.Context) error {
	go s.tick(ctx)
	buf := make([]byte, 2048)
	for {
		n, addr, err := s.conn.ReadFromUDP(buf)
		if err != nil {
			if errors.Is(err, net.ErrClosed) || ctx.Err() != nil {
				return nil
			}
			s.log.Warn("udp read", "error", err.Error())
			continue
		}
		pkt := make([]byte, n)
		copy(pkt, buf[:n])
		s.handle(ctx, addr, pkt)
	}
}

func (s *Server) send(addr *net.UDPAddr, h Header, body []byte) {
	_, _ = s.conn.WriteToUDP(Encode(h, body), addr)
}

func (s *Server) sendError(addr *net.UDPAddr, code string) {
	s.send(addr, Header{Type: TypeError, From: Broadcast, To: NoSlot}, []byte(code))
}

func (s *Server) handle(ctx context.Context, addr *net.UDPAddr, pkt []byte) {
	h, body, err := Decode(pkt)
	if err != nil {
		return
	}
	if h.Type == TypeBind {
		s.bind(ctx, addr, string(body))
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sess := s.byAddr[addr.String()]
	if sess == nil {
		s.sendError(addr, ErrNotBound)
		return
	}
	m := sess.members[int(h.From)]
	if m == nil || m.addr.String() != addr.String() {
		return // "from" slot doesn't match the bound address: drop
	}
	now := s.now()
	m.lastSeen = now
	m.bytesIn += int64(len(pkt))
	switch h.Type {
	case TypeData:
		if len(body) > MaxPayload {
			s.sendError(addr, ErrTooLarge)
			return
		}
		if sec := now.Unix(); sec != m.windowSec {
			m.windowSec, m.windowN = sec, 0
		}
		m.windowN++
		if m.windowN > PacketsPerSec {
			m.dropped++
			return
		}
		m.trackSeq(h.Seq)
		for slot, other := range sess.members {
			if slot == m.slot || (h.To != Broadcast && int(h.To) != slot) {
				continue
			}
			other.bytesOut += int64(len(pkt))
			_, _ = s.conn.WriteToUDP(pkt, other.addr)
		}
	case TypePing:
		// Client measuring RTT to the relay: echo.
		s.send(addr, Header{Type: TypePong, From: Broadcast, To: h.From, Seq: h.Seq}, body)
	case TypePong:
		// Answer to the relay's own PING: body is our send time (µs).
		if len(body) >= 8 {
			sent := int64(binary.LittleEndian.Uint64(body))
			m.rttMS = int((now.UnixMicro() - sent) / 1000)
		}
	case TypeLeave:
		s.removeLocked(ctx, sess, m, "member_left")
	}
}

func (m *member) trackSeq(seq uint32) {
	if !m.sawSeq {
		m.minSeq, m.maxSeq, m.sawSeq = seq, seq, true
	}
	if seq < m.minSeq {
		m.minSeq = seq
	}
	if seq > m.maxSeq {
		m.maxSeq = seq
	}
	m.received++
}

func (m *member) lossPct() float32 {
	if !m.sawSeq {
		return 0
	}
	expected := m.maxSeq - m.minSeq + 1
	if expected == 0 || m.received >= expected {
		return 0
	}
	return float32(expected-m.received) / float32(expected) * 100
}

func (s *Server) bind(ctx context.Context, addr *net.UDPAddr, token string) {
	c, err := tokens.Verify(ctx, token, tokens.AudRelay, s.keys, s.now())
	if err != nil || c.Lobby == "" || c.Slot == nil || *c.Slot < 0 || *c.Slot >= MaxMembers {
		s.sendError(addr, ErrBadToken)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sess := s.byLob[c.Lobby]
	if sess == nil {
		sess = &session{scope: Scope{c.Org, c.Game, c.Env}, lobby: c.Lobby, host: -1, members: map[int]*member{}}
		s.byLob[c.Lobby] = sess
	}
	if sess.scope != (Scope{c.Org, c.Game, c.Env}) {
		s.sendError(addr, ErrBadToken)
		return
	}
	slot := *c.Slot
	if old := sess.members[slot]; old != nil {
		if old.player != c.Sub {
			s.sendError(addr, ErrSessionFull)
			return
		}
		delete(s.byAddr, old.addr.String()) // rebind from a new address
	}
	isNew := sess.members[slot] == nil
	m := &member{slot: slot, player: c.Sub, addr: addr, lastSeen: s.now()}
	if !isNew {
		prev := sess.members[slot]
		m.bytesIn, m.bytesOut = prev.bytesIn, prev.bytesOut
	}
	sess.members[slot] = m
	s.byAddr[addr.String()] = sess
	if sess.host < 0 || sess.members[sess.host] == nil {
		sess.host = lowestSlot(sess)
	}
	slots := sortedSlots(sess)
	body := []byte{byte(slot), byte(sess.host), byte(len(slots))}
	for _, sl := range slots {
		body = append(body, byte(sl))
	}
	s.send(addr, Header{Type: TypeBound, From: Broadcast, To: byte(slot)}, body)
	if isNew {
		for sl, other := range sess.members {
			if sl != slot {
				s.send(other.addr, Header{Type: TypePeerJoined, From: Broadcast, To: byte(sl)}, []byte{byte(slot)})
			}
		}
	}
}

func lowestSlot(sess *session) int {
	slots := sortedSlots(sess)
	if len(slots) == 0 {
		return -1
	}
	return slots[0]
}

func sortedSlots(sess *session) []int {
	out := make([]int, 0, len(sess.members))
	for sl := range sess.members {
		out = append(out, sl)
	}
	sort.Ints(out)
	return out
}

// removeLocked drops a member, migrates the host and reports to Squire.
func (s *Server) removeLocked(ctx context.Context, sess *session, m *member, reason string) {
	delete(sess.members, m.slot)
	delete(s.byAddr, m.addr.String())
	for sl, other := range sess.members {
		s.send(other.addr, Header{Type: TypePeerLeft, From: Broadcast, To: byte(sl)}, []byte{byte(m.slot)})
	}
	if s.sink != nil {
		go s.sink.Event(ctx, Event{Scope: sess.scope, Lobby: sess.lobby, Type: reason, PlayerID: m.player})
	}
	if len(sess.members) == 0 {
		delete(s.byLob, sess.lobby)
		return
	}
	if sess.host == m.slot {
		sess.host = lowestSlot(sess)
		for sl, other := range sess.members {
			s.send(other.addr, Header{Type: TypeHostChanged, From: Broadcast, To: byte(sl)}, []byte{byte(sess.host)})
		}
		if s.sink != nil {
			go s.sink.Event(ctx, Event{Scope: sess.scope, Lobby: sess.lobby, Type: "host_changed", PlayerID: sess.members[sess.host].player})
		}
	}
}

// Kick removes a slot from a session (console or host action in Squire).
func (s *Server) Kick(ctx context.Context, lobby string, slot int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess := s.byLob[lobby]
	if sess == nil || sess.members[slot] == nil {
		return false
	}
	m := sess.members[slot]
	s.sendError(m.addr, ErrKicked)
	s.removeLocked(ctx, sess, m, "member_left")
	return true
}

// End closes a session for everyone.
func (s *Server) End(lobby string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess := s.byLob[lobby]
	if sess == nil {
		return false
	}
	for _, m := range sess.members {
		s.sendError(m.addr, ErrSessionEnded)
		delete(s.byAddr, m.addr.String())
	}
	delete(s.byLob, lobby)
	return true
}

// Sessions returns the number of live sessions and members.
func (s *Server) Sessions() (sessions, members int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, sess := range s.byLob {
		sessions++
		members += len(sess.members)
	}
	return
}

func (s *Server) tick(ctx context.Context) {
	ping := time.NewTicker(PingInterval)
	report := time.NewTicker(ReportInterval)
	defer ping.Stop()
	defer report.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ping.C:
			s.pingAndExpire(ctx)
		case <-report.C:
			s.flushReport(ctx)
		}
	}
}

func (s *Server) pingAndExpire(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	body := make([]byte, 8)
	binary.LittleEndian.PutUint64(body, uint64(now.UnixMicro()))
	for _, sess := range s.byLob {
		for _, m := range sess.members {
			if now.Sub(m.lastSeen) > MemberTimeout {
				s.removeLocked(ctx, sess, m, "member_timeout")
				continue
			}
			s.send(m.addr, Header{Type: TypePing, From: Broadcast, To: byte(m.slot)}, body)
		}
	}
}

// Stats returns and resets per-member telemetry.
func (s *Server) Stats() []Stat {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Stat
	for _, sess := range s.byLob {
		for _, m := range sess.members {
			out = append(out, Stat{Scope: sess.scope, Lobby: sess.lobby, PlayerID: m.player, Slot: m.slot, RTTms: m.rttMS,
				LossPct: m.lossPct(), BytesIn: m.bytesIn, BytesOut: m.bytesOut})
			m.bytesIn, m.bytesOut, m.received, m.sawSeq = 0, 0, 0, false
		}
	}
	return out
}

func (s *Server) flushReport(ctx context.Context) {
	stats := s.Stats()
	if len(stats) > 0 && s.sink != nil {
		s.sink.Report(ctx, stats)
	}
}
