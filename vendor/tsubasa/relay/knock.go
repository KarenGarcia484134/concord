// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package relay

import (
	"crypto/rand"
	"errors"
	"net"
	"slices"
	"sync"
	"time"

	"github.com/AFK-in-RL/tsubasa/crypto"
	"github.com/AFK-in-RL/tsubasa/internal/frame"
	"github.com/AFK-in-RL/tsubasa/link"
)

// Some networks cut a flow after a few datagrams if it was begun inside, and let one be that was begun outside. Behind such a one
// the server begins the flows. The client says which it is about to open (link.WantKnock), over one that still carries; the server
// sends a datagram from the port that the flow goes to, to the one that it comes from, and says so; and then the client sends its hello.
// That datagram is a don't-care to both ends. The client's router, which knows of no such flow, throws it away, and a client takes it for nothing of
// its own; it is there for the network to see.
//
// Whether that helps is found out as it is for the name of a site (flows.go), by a flow that carries nothing else: byServer is the name
// that it is kept under. Nothing is asked for where no flow is cut, or with Config.Knock off, which takes the capability
// (crypto.CapKnock) out of what an end says it has.

const (
	byServer = "(the server)" // no site can have it: a name with a space

	knockLen    = 32 // a knock: random, and a first nibble no handshake or record begins with
	knockCopies = 3  // one may be lost, and then it has not been there
	knockBurst  = 64 // knocks a session may have in each knockEvery, at the most
	knockEvery  = 10 * time.Second
	knockSlack  = 250 * time.Millisecond // the word that one was sent is due within the round trips that takes, and this beyond them
	knockAgain  = 10 * time.Minute       // after one that was of no use another flow finds out, which costs nobody anything
)

// errKnockPort is a knock for a port that the server cannot send by.
var errKnockPort = errors.New("knock: the server cannot send by that port")

// canKnock says whether the server of l's session can be asked to begin the flow that wc is for, to its port at to.
func (c Config) canKnock(l *link.Link, wc wireConn, to *net.UDPAddr) bool {
	_, udp := wc.(sock)
	return c.Knock && udp && l.PeerAnnounced(crypto.CapKnock) && !l.KnockRefused(uint16(to.Port))
}

// knockFirst has the server begin the flow that wc is for, to its port at to, and says whether it did.
func (c Config) knockFirst(l *link.Link, wc wireConn, to *net.UDPAddr) bool {
	k := l.WantKnock(uint16(wc.(sock).LocalAddr().(*net.UDPAddr).Port), uint16(to.Port))
	if l.AwaitKnock(k, 4*l.HandshakeRTT()+knockSlack) {
		return true
	}
	why := "has not said that it did"
	if l.KnockRefused(k.Server) {
		why = "cannot send by that port"
	}
	c.logf("the server is not to begin a flow to %v: it %s", to, why)
	return false
}

// findsOut says that a flow is there to find out whether it helps that the server begins it.
func (ch choice) findsOut() bool { return ch.site == byServer && ch.limps }

// untried says that a flow which was to find that out has come to nothing: nobody answered it in time, or it has been left for another.
func (c Config) untried(answered bool) {
	if c.findsOut() {
		c.Sites.untried(c.kind, c.to.Port(), answered)
	}
}

// untried has the next flow find it out: at once, or, if nobody answers such flows, after as long as that has been so.
func (s *Sites) untried(kind string, port uint16, answered bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.tries, byServer)
	at, now := atPort(byServer, port), time.Now()
	since, again := s.odd[kind+at]
	switch {
	case answered:
		delete(s.odd, kind+at)
	case !again:
		if s.odd == nil {
			s.odd = make(map[string]time.Time)
		}
		s.odd[kind+at] = now
	default:
		f := s.farLocked(kind)
		if f.Off == nil {
			f.Off = make(map[string]time.Time)
		}
		f.Off[at] = now.Add(min(now.Sub(since), knockAgain) - knockAgain)
		s.keepFar(kind, f)
	}
}

// knocks is what a server has knocked for one session: the knocks it sent that are still asked for, and how many
// it has sent lately.
type knocks struct {
	mu    sync.Mutex
	sent  []frame.Knock
	since time.Time
	count int
}

// knockFor knocks the flows that a session's client asks for, and names back the knocks it has sent and still is
// asked for. One that is not sent this time is not named, and is asked for again, except one for a port that the server
// cannot send by: that is refused, named back with server port 0 at once, since no knock can come from it.
func (s *Server) knockFor(ss *serverSession, asked []frame.Knock, addr *net.UDPAddr) {
	if !s.cfg.Knock {
		return
	}
	kn := &ss.knock
	kn.mu.Lock()
	defer kn.mu.Unlock()
	kn.sent = slices.DeleteFunc(kn.sent, func(k frame.Knock) bool { return !slices.Contains(asked, k) })
	var named, refused []frame.Knock
	for _, k := range asked {
		if !slices.Contains(kn.sent, k) {
			if !kn.allow(time.Now()) {
				continue
			}
			to := &net.UDPAddr{IP: addr.IP, Port: int(k.Port), Zone: addr.Zone}
			if err := s.sendKnock(k.Server, to, addr); err != nil {
				s.cfg.logf("knock for %v from port %d: %v", to, k.Server, err)
				if errors.Is(err, errKnockPort) {
					refused = append(refused, frame.Knock{Port: k.Port, Nonce: k.Nonce}) // server port 0: refused
				}
				continue
			}
			kn.sent = append(kn.sent, k)
			s.cfg.logf("knocked %v from port %d, for a flow of the client", to, k.Server)
		}
		named = append(named, k)
	}
	ss.link.SayKnocked(append(named, refused...))
}

// allow says whether one more knock may be sent now. Caller holds kn.mu.
func (kn *knocks) allow(now time.Time) bool {
	if now.Sub(kn.since) >= knockEvery {
		kn.since, kn.count = now, 0
	}
	if kn.count >= knockBurst {
		return false
	}
	kn.count++
	return true
}

// knockDatagram is the knock itself: random, and of no shape that a tsubasa reader takes for its own.
func knockDatagram() []byte {
	b := make([]byte, knockLen)
	_, _ = rand.Read(b)
	b[0] = 0x20 | b[0]&0x0f
	return b
}

// sendKnock sends a knock to the client's address to, by the port of the server's that the flow goes to: from the socket there,
// at the address that the client's flow of from came to; or, for a port that the server lends and has no socket on, from the
// socket that such a port leads to, marked for the host's rules to send it by that port (Config.ByLent).
func (s *Server) sendKnock(port uint16, to, from *net.UDPAddr) error {
	conn := s.conn
	if set, ok := conn.(*PortSet); ok {
		if len(set.socks) == 0 {
			return errKnockPort // it is under TCP headers alone
		}
		at := set.sockFor(from)
		if at >= len(set.socks) {
			at = 0
		}
		near := set.socks[at].LocalAddr().(*net.UDPAddr)
		if i := slices.IndexFunc(set.socks, func(c *net.UDPConn) bool {
			la := c.LocalAddr().(*net.UDPAddr)
			return uint16(la.Port) == port && la.IP.Equal(near.IP)
		}); i >= 0 {
			at = i
		}
		conn = set.socks[at]
	}
	send := conn.WriteToUDP
	if la, ok := conn.LocalAddr().(*net.UDPAddr); !ok || uint16(la.Port) != port {
		c, can := conn.(interface {
			WriteMsgUDP(b, oob []byte, to *net.UDPAddr) (n, oobn int, err error)
		})
		if s.cfg.ByLent == nil || !can {
			return errKnockPort
		}
		mark, ok := s.cfg.ByLent(port)
		if !ok {
			return errKnockPort
		}
		send = func(b []byte, to *net.UDPAddr) (int, error) {
			n, _, err := c.WriteMsgUDP(b, marks(mark), to)
			if err != nil {
				err = errKnockPort // unmarked it would leave by another port, and be of no use
			}
			return n, err
		}
	}
	for range knockCopies {
		if _, err := send(knockDatagram(), to); err != nil {
			return err
		}
	}
	return nil
}
