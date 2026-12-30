// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

// Package local is how a program of ours is asked, over HTTP, on the machine it runs on: at a
// socket file, or at an address and port.
//
// Who may write its configuration may have it do anything, and nobody else may. A socket file
// is for the system to open to him alone (Listen). At an address and port anybody on the machine
// can ask, and nobody says who does: what is answered there is what the program names (Guard),
// and all that it does not name, or comes to do one day, is not. There is no password: it would
// be in a file, and that is for who may read the file again.
package local

import (
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// Listen opens addr: unix:PATH, a socket file, or an address and port. The socket is for who may
// write the file config. where is addr as whoever asks there has it.
func Listen(addr, config string) (ln net.Listener, where string, err error) {
	path, ok := strings.CutPrefix(addr, "unix:")
	if !ok {
		ln, err = net.Listen("tcp", addr)
		return ln, "http://" + addr + "/", err
	}
	if len(path) > MaxPath {
		return nil, "", fmt.Errorf("the socket %s is a path of %d bytes, and this system takes %d at most: name a shorter one", path, len(path), MaxPath)
	}
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode()&os.ModeSocket == 0 {
			return nil, "", fmt.Errorf("%s is there and is not a socket: it is left as it is", path)
		}
		if c, err := net.DialTimeout("unix", path, time.Second); err == nil {
			c.Close()
			return nil, "", fmt.Errorf("another program answers at %s", path)
		}
		_ = os.Remove(path) // left by a run that did not get to remove it
	}
	if ln, err = listen(path); err != nil {
		return nil, "", err
	}
	if err := give(path, config); err != nil {
		ln.Close()
		return nil, "", fmt.Errorf("the socket %s: %w", path, err)
	}
	return ln, addr, nil
}

// Guard has h answer who comes by a socket file, and who comes by an address and port in what
// open names alone, each a pattern of http.ServeMux. Neither may be a page that a browser shows.
func Guard(h http.Handler, open ...string) http.Handler {
	anybody := http.NewServeMux()
	for _, what := range open {
		anybody.Handle(what, h)
	}
	refuse := func(w http.ResponseWriter, why string) { http.Error(w, why, http.StatusForbidden) }
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		at, _ := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
		file := at != nil && at.Network() == "unix"
		_, named := anybody.Handler(r)
		origin := r.Header.Get("Origin")
		switch {
		case !file && !onLoopback(r.RemoteAddr):
			refuse(w, "this is for programs of the same machine")
		case !file && !isLoopback("http://"+r.Host):
			// A page can have its site's name lead here once it is loaded. The browser takes what
			// it asks for one of its own then, and names no origin; but the name is there.
			refuse(w, "this is asked by a loopback address, or as localhost")
		case strings.EqualFold(r.Header.Get("Sec-Fetch-Site"), "cross-site"), origin != "" && !isLoopback(origin):
			refuse(w, "this is not for the page of a site")
		case !file && named == "":
			refuse(w, "this is not to be had at an address and port, where anybody on this machine can ask: only by the socket file (unix:PATH), which is for who may write the configuration")
		default:
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			h.ServeHTTP(w, r)
		}
	})
}

func onLoopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	return err == nil && net.ParseIP(host).IsLoopback()
}

func isLoopback(origin string) bool {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.User != nil {
		return false
	}
	return strings.EqualFold(u.Hostname(), "localhost") || net.ParseIP(u.Hostname()).IsLoopback()
}
