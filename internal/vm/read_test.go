package vm

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/zheng1/beefkvm/internal/apcp"
)

// recConn records each Write call separately.
type recConn struct{ writes [][]byte }

func (c *recConn) Read([]byte) (int, error) { return 0, nil }
func (c *recConn) Write(b []byte) (int, error) {
	c.writes = append(c.writes, append([]byte(nil), b...))
	return len(b), nil
}

// The answer to VDISK_READ goes out in one write and is byte-for-byte what
// the frame-per-call version sent: READ_DATA per blkFactor blocks, zeros
// past the end of the image, then CLIENT_STATUS 0.
func TestVdiskReadSingleWrite(t *testing.T) {
	const bs = 2048
	img := make([]byte, 5*bs) // blocks 0..4
	for i := range img {
		img[i] = byte(i/bs + 1)
	}
	path := filepath.Join(t.TempDir(), "x.iso")
	if err := os.WriteFile(path, img, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	conn := &recConn{}
	s := &Session{Conn: conn, WriteMu: &sync.Mutex{}, Media: &Media{f: f, blockSize: bs, blocks: 5}}
	request := func(start, n, bf uint32) apcp.Frame {
		p := make([]byte, 14)
		binary.BigEndian.PutUint16(p[0:2], 0)
		binary.BigEndian.PutUint32(p[2:6], start)
		binary.BigEndian.PutUint32(p[6:10], n)
		binary.BigEndian.PutUint32(p[10:14], bf)
		return apcp.Frame{Type: apcp.MsgVdiskRead, Payload: p}
	}
	frame := func(typ uint16, body []byte) []byte { return apcp.Frame{Type: typ, Payload: body}.Encode() }
	readData := func(start, n int, data []byte) []byte {
		b := make([]byte, 10+len(data))
		binary.BigEndian.PutUint32(b[2:6], uint32(start))
		binary.BigEndian.PutUint32(b[6:10], uint32(n))
		copy(b[10:], data)
		return frame(apcp.MsgVdiskReadData, b)
	}
	status := frame(apcp.MsgClientStatus, make([]byte, 6))
	zeros := make([]byte, 2*bs)

	cases := []struct {
		start, n, bf uint32
		want         []byte
	}{
		// blocks 3-4 from the file, then 5-6 past its end
		{3, 4, 2, bytes.Join([][]byte{readData(3, 2, img[3*bs:5*bs]), readData(5, 2, zeros), status}, nil)},
		// reuses the buffer: block 5 must be zeros, not block 4's bytes again
		{4, 2, 2, bytes.Join([][]byte{readData(4, 2, append(append([]byte(nil), img[4*bs:5*bs]...), zeros[:bs]...)), status}, nil)},
		// bf 0 means one frame for the whole request
		{0, 2, 0, bytes.Join([][]byte{readData(0, 2, img[:2*bs]), status}, nil)},
	}
	for i, c := range cases {
		conn.writes = nil
		if err := s.handle(request(c.start, c.n, c.bf)); err != nil {
			t.Fatal(err)
		}
		if len(conn.writes) != 1 {
			t.Fatalf("case %d: %d writes, want 1", i, len(conn.writes))
		}
		if !bytes.Equal(conn.writes[0], c.want) {
			t.Fatalf("case %d: answer differs from the per-frame encoding (got %d bytes, want %d)", i, len(conn.writes[0]), len(c.want))
		}
	}
}
