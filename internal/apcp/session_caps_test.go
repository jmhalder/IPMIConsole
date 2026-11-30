package apcp

import (
	"encoding/binary"
	"io"
	"net"
	"strings"
	"testing"
)

// fakeBMC answers one SessionRequest with the given capability and reports
// what the client offered.
func fakeBMC(t *testing.T, reply uint32) (dial func() (net.Conn, error), offered chan uint32) {
	offered = make(chan uint32, 1)
	dial = func() (net.Conn, error) {
		client, server := net.Pipe()
		go func() {
			defer server.Close()
			req := make([]byte, SessionRequestLen)
			if _, err := io.ReadFull(server, req); err != nil {
				return
			}
			offered <- binary.BigEndian.Uint32(req[16:20])
			setup := make([]byte, SessionRequestLen)
			copy(setup[0:4], MagicAPCP[:])
			binary.BigEndian.PutUint32(setup[4:8], SessionRequestLen)
			binary.BigEndian.PutUint16(setup[8:10], SessionSetupStatusOK)
			setup[12] = 2
			binary.BigEndian.PutUint32(setup[14:18], reply)
			server.Write(setup)
			io.Copy(io.Discard, server)
		}()
		return client, nil
	}
	return dial, offered
}

func TestSessionConnectionTypes(t *testing.T) {
	cases := []struct {
		name          string
		offer, reply  uint32
		wantOffer     uint32
		wantTLS, fail bool
	}{
		{"default offers cleartext or SSL, BMC picks SSL", 0, ConnSSL, ConnCleartext | ConnSSL, true, false},
		{"cleartext accepted", ConnCleartext, ConnCleartext, ConnCleartext, false, false},
		{"cleartext asked, BMC insists on SSL", ConnCleartext, ConnSSL, ConnCleartext, true, false},
		{"BMC accepts nothing offered", ConnCleartext, 0, ConnCleartext, false, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dial, offered := fakeBMC(t, c.reply)
			upgraded := false
			s := &Session{
				Dial: dial,
				UpgradeTLS: func(raw net.Conn) (net.Conn, error) {
					upgraded = true
					return raw, nil
				},
				Type:         SessionTypeVM,
				SkipLogin:    true,
				Capabilities: c.offer,
			}
			err := s.Open()
			if got := <-offered; got != c.wantOffer {
				t.Errorf("offered %d, want %d", got, c.wantOffer)
			}
			if c.fail {
				if err == nil || !strings.Contains(err.Error(), "none of the offered") {
					t.Fatalf("Open = %v, want a refusal error", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer s.Conn.Close()
			if upgraded != c.wantTLS {
				t.Errorf("TLS upgrade = %v, want %v", upgraded, c.wantTLS)
			}
		})
	}
}
