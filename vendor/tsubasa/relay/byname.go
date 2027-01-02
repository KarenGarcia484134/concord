// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package relay

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"net/netip"
	"os"
	"strings"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/AFK-in-RL/tsubasa/crypto"
	rstream "github.com/AFK-in-RL/tsubasa/internal/stream"
)

// namedPrefix opens a stream to an address that is not known yet where it is opened:
// "dns:RESOLVER/NAME:PORT" (crypto.CapNamed). A program there has asked RESOLVER for NAME, and
// a round trip later would connect to what that says. The server asks it the same, and connects
// to that now.
//
// It connects to an address on the internet alone. One on a private network is there where the
// program is, and not here: with nothing else to go by the stream is reset with resetNoAddress,
// before a byte of it has gone anywhere, and its opener goes by the answer that it has by then.
const namedPrefix = "dns:"

const (
	askedAgain = 250 * time.Millisecond // a question that is lost is, and after twice as long each time
	askedFor   = 2 * time.Second        // its opener has an answer of its own sooner than a resolver that takes longer
)

var errNoAddress = errors.New("its resolver has no address for it on the internet")

// dialNamed connects to what is behind the prefix, by what out opens from here.
func dialNamed(ctx context.Context, out func(ctx context.Context, network, addr string) (net.Conn, error), what string) (net.Conn, error) {
	resolver, to, _ := strings.Cut(what, "/")
	name, port, err := net.SplitHostPort(to)
	if err != nil {
		return nil, err
	}
	asks, cancel := context.WithTimeout(ctx, askedFor)
	at, err := resolve4(asks, out, resolver, name)
	cancel()
	if err != nil {
		return nil, fmt.Errorf("%w (%v)", errNoAddress, err)
	}
	err = errNoAddress
	for i, a := range at {
		if !open(a) {
			continue
		}
		until, _ := ctx.Deadline()
		one, cancel := context.WithTimeout(ctx, time.Until(until)/time.Duration(len(at)-i))
		var c net.Conn
		c, err = out(one, "tcp", net.JoinHostPort(a.String(), port))
		cancel()
		if err == nil {
			return c, nil
		}
	}
	return nil, err
}

// resolve4 has the IPv4 addresses that resolver, an address and port, gives name.
func resolve4(ctx context.Context, out func(ctx context.Context, network, addr string) (net.Conn, error), resolver, name string) ([]netip.Addr, error) {
	n, err := dnsmessage.NewName(name + ".")
	if err != nil {
		return nil, err
	}
	var opt dnsmessage.ResourceHeader
	_ = opt.SetEDNS0(1232, dnsmessage.RCodeSuccess, false) // an answer as long as fits in a packet
	q := dnsmessage.Message{
		Header:      dnsmessage.Header{ID: uint16(rand.Uint32()), RecursionDesired: true},
		Questions:   []dnsmessage.Question{{Name: n, Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET}},
		Additionals: []dnsmessage.Resource{{Header: opt, Body: &dnsmessage.OPTResource{}}},
	}
	msg, err := q.Pack()
	if err != nil {
		return nil, err
	}
	c, err := out(ctx, "udp", resolver)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	defer context.AfterFunc(ctx, func() { _ = c.Close() })()
	buf := make([]byte, 1<<16-1)
	for wait := askedAgain; ; wait *= 2 {
		if _, err := c.Write(msg); err != nil {
			return nil, err
		}
		_ = c.SetReadDeadline(time.Now().Add(wait))
		for {
			n, err := c.Read(buf)
			if errors.Is(err, os.ErrDeadlineExceeded) {
				break
			}
			if err != nil {
				return nil, err
			}
			if at, ok := answersTo(buf[:n], q); ok {
				return at, nil
			}
		}
	}
}

// answersTo reads the addresses in b, if it is the answer to q.
func answersTo(b []byte, q dnsmessage.Message) (at []netip.Addr, ok bool) {
	var p dnsmessage.Parser
	h, err := p.Start(b)
	if err != nil || !h.Response || h.ID != q.ID {
		return nil, false
	}
	asked, err := p.Question()
	if err != nil || asked.Type != q.Questions[0].Type || !strings.EqualFold(asked.Name.String(), q.Questions[0].Name.String()) || p.SkipAllQuestions() != nil {
		return nil, false
	}
	for {
		r, err := p.AnswerHeader()
		if err != nil {
			return at, true
		}
		if r.Type != dnsmessage.TypeA {
			_ = p.SkipAnswer()
		} else if a, err := p.AResource(); err == nil {
			at = append(at, netip.AddrFrom4(a.A))
		}
	}
}

// ---- client ----

// NamesAvailable says whether streams may be opened by a name (OpenNamed).
func (c *Client) NamesAvailable() bool {
	l := c.currentLink()
	return l != nil && l.Has(crypto.CapStream|crypto.CapNamed)
}

// OpenNamed is OpenStream to a port of the address that resolver gives a name, addr being
// name:port. What the server connects to is on the internet: where there is no such address
// the first Read fails, by which NoAddress knows it.
func (c *Client) OpenNamed(resolver netip.AddrPort, addr string) (net.Conn, error) {
	if !c.NamesAvailable() {
		return nil, ErrNoStreams
	}
	return c.open(atResolver(resolver, addr), false)
}

func atResolver(resolver netip.AddrPort, addr string) string {
	return namedPrefix + resolver.String() + "/" + addr
}

// NoAddress says whether err is a stream's that was opened by a name which has no address on
// the internet. What was written to it has gone nowhere.
func NoAddress(err error) bool {
	var reset *rstream.ResetError
	return errors.As(err, &reset) && reset.Code == resetNoAddress
}
