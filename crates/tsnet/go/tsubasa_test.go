//go:build ctstest

package main

import (
	"bytes"
	"io"
	"testing"
	"time"
)

func TestTsubasaLoopback(t *testing.T) {
	for _, mode := range []string{"obfs", "quic"} {
		t.Run(mode, func(t *testing.T) {
			look := ""
			if mode == "quic" {
				look = mode
			}
			fixture, err := startTsubasaFixture(look, false)
			if err != nil {
				t.Fatal(err)
			}
			defer fixture.close()
			client, err := startTestTsubasaClient(fixture, look)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := stopTestTsubasaClient(client); err != nil {
					t.Error(err)
				}
			}()
			stream, err := client.native.OpenStream(fixture.tcp)
			if err != nil {
				t.Fatal(err)
			}
			defer stream.Close()
			deadline := time.Now().Add(10 * time.Second)
			if err := stream.SetDeadline(deadline); err != nil {
				t.Fatal(err)
			}
			data := []byte("stream payload")
			if _, err := stream.Write(data); err != nil {
				t.Fatal(err)
			}
			read := make([]byte, len(data))
			if _, err := io.ReadFull(stream, read); err != nil || !bytes.Equal(read, data) {
				t.Fatalf("stream echo = %q, %v", read, err)
			}
			flow, err := client.native.OpenUDP(fixture.udp)
			if err != nil {
				t.Fatal(err)
			}
			defer flow.Close()
			if err := flow.SetReadDeadline(deadline); err != nil {
				t.Fatal(err)
			}
			data = []byte("datagram payload")
			if err := flow.SendDatagram(data); err != nil {
				t.Fatal(err)
			}
			got, err := flow.ReadDatagram()
			if err != nil || !bytes.Equal(got, data) {
				t.Fatalf("UDP echo = %q, %v", got, err)
			}
		})
	}
}
