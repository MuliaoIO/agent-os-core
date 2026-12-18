package wireconn

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"

	"github.com/MuliaoIO/agent-os-core/envelope"
)

// socketPair is a connected pair of unix stream sockets as *net.UnixConn.
func socketPair(t *testing.T) (*net.UnixConn, *net.UnixConn) {
	t.Helper()
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	conn := func(fd int, name string) *net.UnixConn {
		f := os.NewFile(uintptr(fd), name)
		c, err := net.FileConn(f)
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		return c.(*net.UnixConn)
	}
	return conn(fds[0], "a"), conn(fds[1], "b")
}

func devNull(t *testing.T) *os.File {
	t.Helper()
	f, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

// read is one recvmsg as the kernel returned it.
type read struct {
	data string
	fds  int
}

// recvAll reads everything with recvmsg, a buffer of bufSize and control
// room for MaxFDsPerEnvelope descriptors, until EOF.
func recvAll(t *testing.T, c *net.UnixConn, bufSize int) []read {
	t.Helper()
	var out []read
	for {
		buf := make([]byte, bufSize)
		oob := make([]byte, syscall.CmsgSpace(4*envelope.MaxFDsPerEnvelope))
		n, oobn, flags, _, err := c.ReadMsgUnix(buf, oob)
		if flags&syscall.MSG_CTRUNC != 0 {
			t.Fatalf("control message truncated")
		}
		nfd := 0
		if oobn > 0 {
			msgs, perr := syscall.ParseSocketControlMessage(oob[:oobn])
			if perr != nil {
				t.Fatal(perr)
			}
			for i := range msgs {
				fds, _ := syscall.ParseUnixRights(&msgs[i])
				nfd += len(fds)
				for _, fd := range fds {
					syscall.Close(fd)
				}
			}
		}
		if n > 0 || nfd > 0 {
			out = append(out, read{string(buf[:n]), nfd})
		}
		if err == io.EOF || (err == nil && n == 0) {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

type segment struct {
	data string
	fds  int
}

// sendAll writes every segment (each in one sendmsg, its descriptors with
// it) before anything is read, then closes the writing side.
func sendAll(t *testing.T, w *net.UnixConn, segs []segment) {
	t.Helper()
	for _, s := range segs {
		var oob []byte
		if s.fds > 0 {
			fds := make([]int, s.fds)
			for i := range fds {
				fds[i] = int(devNull(t).Fd())
			}
			oob = syscall.UnixRights(fds...)
		}
		n, _, err := w.WriteMsgUnix([]byte(s.data), oob, nil)
		if err != nil || n != len(s.data) {
			t.Fatalf("write %q: n=%d err=%v", s.data, n, err)
		}
	}
	if err := w.CloseWrite(); err != nil {
		t.Fatal(err)
	}
}

// TestKernel_FDArrivalProperties pins the three properties of unix stream
// sockets the descriptor queue rests on (KIND-DESIGN 1.5 rule 11), on the
// platform it runs on — macOS and Linux both run it in CI. Measured
// 12-14 on macOS 26.7 (xnu-12377) and Linux 7.0: each platform merges a
// descriptor's segment with its neighbours on a different side (macOS
// with what follows, Linux with what precedes), which is why none of the
// three properties is about merging with plain data. If a kernel update
// breaks one, this goes red before the queue starts pairing descriptors
// with the wrong envelope.
//
//  1. a descriptor never arrives before the bytes sent ahead of it;
//  2. it arrives no later than the read that returns the first byte of the
//     sendmsg it rode with;
//  3. two segments that both carry descriptors never come in one read;
//
// It also records (4) which side plain bytes merge on — macOS never puts
// bytes sent before a descriptor's segment in its read, Linux never bytes
// sent after it. wireconn does not rely on 4; it is checked so a change
// in it is noticed.
func TestKernel_FDArrivalProperties(t *testing.T) {
	cases := []struct {
		name string
		segs []segment
		buf  int
	}{
		{"plain, fd, plain", []segment{{"{A}\n", 0}, {"{B}\n", 1}, {"{C}\n", 0}}, 64 << 10},
		{"two fd segments back to back", []segment{{"{A}\n", 0}, {"{B}\n", 1}, {"{D}\n", 2}, {"{C}\n", 0}}, 64 << 10},
		{"reads smaller than a segment", []segment{{"{A}\n", 0}, {"{B}\n", 1}, {"{C}\n", 0}}, 3},
		{"fd segment larger than one read", []segment{{"{A}\n", 0}, {"{B" + strings.Repeat("x", 200000) + "}\n", 1}, {"{C}\n", 0}}, 64 << 10},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w, r := socketPair(t)
			_ = w.SetWriteBuffer(4 << 20)
			_ = r.SetReadBuffer(4 << 20)
			sendAll(t, w, tc.segs)
			reads := recvAll(t, r, tc.buf)

			// Where each segment starts in the byte stream.
			starts := make([]int, len(tc.segs))
			total := 0
			for i, s := range tc.segs {
				starts[i] = total
				total += len(s.data)
			}
			// Walk the reads: [off, off+len) is what each returned.
			off := 0
			seenFD := 0 // how many fd segments have delivered
			for ri, rd := range reads {
				end := off + len(rd.data)
				var fdSegsStartingHere []int
				for i, s := range tc.segs {
					if s.fds > 0 && starts[i] >= off && starts[i] < end {
						fdSegsStartingHere = append(fdSegsStartingHere, i)
					}
				}
				// 3: never two fd segments in one read.
				if len(fdSegsStartingHere) > 1 {
					t.Fatalf("read %d holds the starts of fd segments %v", ri, fdSegsStartingHere)
				}
				if rd.fds > 0 {
					// 1 and 2: the descriptors come with the read holding the
					// first byte of their segment — not earlier, not later.
					if len(fdSegsStartingHere) != 1 {
						t.Fatalf("read %d (bytes %d..%d) brought %d fds but holds no fd segment's first byte", ri, off, end, rd.fds)
					}
					seg := fdSegsStartingHere[0]
					want := tc.segs[seg].fds
					if rd.fds != want {
						t.Fatalf("read %d brought %d fds, its segment sent %d", ri, rd.fds, want)
					}
					// 4 (observed, not relied on): which side plain
					// bytes merge on.
					switch runtime.GOOS {
					case "darwin":
						if starts[seg] != off {
							t.Fatalf("read %d: fd segment starts at %d, the read at %d (macOS: bytes before a descriptor's segment never share its read)", ri, starts[seg], off)
						}
					case "linux":
						if segEnd := starts[seg] + len(tc.segs[seg].data); end > segEnd {
							t.Fatalf("read %d runs to %d past its fd segment's end %d (Linux: bytes after a descriptor's segment never share its read)", ri, end, segEnd)
						}
					}
					seenFD++
				} else if len(fdSegsStartingHere) == 1 {
					t.Fatalf("read %d holds the first byte of fd segment %d but brought no fd", ri, fdSegsStartingHere[0])
				}
				off = end
			}
			if off != total {
				t.Fatalf("read %d of %d bytes", off, total)
			}
		})
	}
}

// The reader pairs descriptors with the envelopes that declared them,
// whichever side the platform merges on.
func TestReader_PairsDescriptorsByCount(t *testing.T) {
	w, r := socketPair(t)
	f := devNull(t)
	mk := func(id string) envelope.Envelope {
		return envelope.Envelope{V: envelope.SchemaVersion, Kind: envelope.KindPing, ID: id, Ts: envelope.NowUTC()}
	}
	if err := WriteEnvelope(w, mk("A")); err != nil {
		t.Fatal(err)
	}
	if err := WriteEnvelope(w, mk("B"), f); err != nil {
		t.Fatal(err)
	}
	if err := WriteEnvelope(w, mk("C"), f, f); err != nil {
		t.Fatal(err)
	}
	if err := WriteEnvelope(w, mk("D")); err != nil {
		t.Fatal(err)
	}
	w.CloseWrite()
	rd := NewReader(r)
	want := map[string]int{"A": 0, "B": 1, "C": 2, "D": 0}
	for _, id := range []string{"A", "B", "C", "D"} {
		env, files, _, err := rd.ReadEnvelope(envelope.MaxEnvelopeBytes, jsonDecode)
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		if env.ID != id || len(files) != want[id] || env.FDs != want[id] {
			t.Fatalf("got %s with %d files (fds=%d), want %s with %d", env.ID, len(files), env.FDs, id, want[id])
		}
		for _, f := range files {
			f.Close()
		}
	}
	if err := rd.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestReader_MissingDescriptorsIsAProtocolError(t *testing.T) {
	w, r := socketPair(t)
	env := envelope.Envelope{V: envelope.SchemaVersion, Kind: envelope.KindPing, ID: "X", Ts: envelope.NowUTC(), FDs: 1}
	line, _ := Line(env)
	if _, err := w.Write(line); err != nil { // says 1, sends none
		t.Fatal(err)
	}
	_, _, _, err := NewReader(r).ReadEnvelope(envelope.MaxEnvelopeBytes, jsonDecode)
	if !errors.Is(err, ErrMissingFDs) {
		t.Fatalf("err = %v, want ErrMissingFDs", err)
	}
}

func TestReader_UnclaimedDescriptorsReportedOnClose(t *testing.T) {
	w, r := socketPair(t)
	env := envelope.Envelope{V: envelope.SchemaVersion, Kind: envelope.KindPing, ID: "X", Ts: envelope.NowUTC()}
	line, _ := Line(env)                                   // says 0 …
	if err := WriteLine(w, line, devNull(t)); err != nil { // … sends 1
		t.Fatal(err)
	}
	rd := NewReader(r)
	if err := rd.Peek(); err != nil { // the descriptor is queued, no line claimed it
		t.Fatal(err)
	}
	if err := rd.Close(); !errors.Is(err, ErrUnclaimedFDs) {
		t.Fatalf("Close = %v, want ErrUnclaimedFDs", err)
	}
	// Read as a line, the same descriptor is refused at the line.
	w2, r2 := socketPair(t)
	if err := WriteLine(w2, line, devNull(t)); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := NewReader(r2).ReadEnvelope(envelope.MaxEnvelopeBytes, jsonDecode); !errors.Is(err, ErrUnclaimedFDs) {
		t.Fatalf("ReadEnvelope = %v, want ErrUnclaimedFDs", err)
	}
}

func TestReader_TooManyDescriptorsRefused(t *testing.T) {
	_, r := socketPair(t)
	if _, err := NewReader(r).TakeFDs(envelope.MaxFDsPerEnvelope + 1); !errors.Is(err, ErrTooManyFDs) {
		t.Fatalf("err = %v, want ErrTooManyFDs", err)
	}
	w, _ := socketPair(t)
	files := make([]*os.File, envelope.MaxFDsPerEnvelope+1)
	for i := range files {
		files[i] = devNull(t)
	}
	if err := WriteEnvelope(w, envelope.Envelope{ID: "X"}, files...); !errors.Is(err, ErrTooManyFDs) {
		t.Fatalf("write err = %v, want ErrTooManyFDs", err)
	}
}

func TestReader_LineCapAndMissingTrailingNewline(t *testing.T) {
	w, r := socketPair(t)
	w.Write([]byte("aaaaaa\n"))
	if _, err := NewReader(r).ReadLine(3); !errors.Is(err, ErrLineTooLong) {
		t.Fatalf("err = %v, want ErrLineTooLong", err)
	}
	w2, r2 := socketPair(t)
	w2.Write([]byte("hello"))
	w2.CloseWrite()
	got, err := NewReader(r2).ReadLine(1024)
	if err != nil || string(got) != "hello" {
		t.Fatalf("got %q, %v; want hello", got, err)
	}
}

func jsonDecode(b []byte, e *envelope.Envelope) error { return json.Unmarshal(b, e) }

func namedFile(t *testing.T, content string) *os.File {
	t.Helper()
	p := filepath.Join(t.TempDir(), content)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

// rawSend writes env as it is (its FDs as given) with files, in one sendmsg:
// a sender whose count and descriptors may disagree.
func rawSend(t *testing.T, w *net.UnixConn, env envelope.Envelope, files ...*os.File) {
	t.Helper()
	line, _ := Line(env)
	var oob []byte
	if len(files) > 0 {
		fds := make([]int, len(files))
		for i, f := range files {
			fds[i] = int(f.Fd())
		}
		oob = syscall.UnixRights(fds...)
	}
	if _, _, err := w.WriteMsgUnix(line, oob, nil); err != nil {
		t.Fatal(err)
	}
}

func pingWith(id string, fds int) envelope.Envelope {
	return envelope.Envelope{V: envelope.SchemaVersion, Kind: envelope.KindPing, ID: id, Ts: envelope.NowUTC(), FDs: fds}
}

// A declares 1 and carries 2; B, after it, declares none. A's extra must
// not go to B: refused before A is handed out. (B declaring 1 is the one
// case the read-based pairing cannot tell from an honest pair when A and
// B share a read — the same sender mixing up its own two lines.)
func TestReader_OverAttachRefusedAtTheSender(t *testing.T) {
	w, r := socketPair(t)
	rawSend(t, w, pingWith("A", 1), namedFile(t, "A1"), namedFile(t, "A2"))
	rawSend(t, w, pingWith("B", 0))
	w.CloseWrite()
	env, files, _, err := NewReader(r).ReadEnvelope(envelope.MaxEnvelopeBytes, jsonDecode)
	if !errors.Is(err, ErrUnclaimedFDs) {
		t.Fatalf("%s: files %d, err %v; want ErrUnclaimedFDs at A", env.ID, len(files), err)
	}
}

// A declares 1 and carries none; B declares 1 and carries one, both sent
// before anything is read (on Linux they share a read). A must not take
// B's descriptor.
func TestReader_UnderAttachDoesNotStealTheNext(t *testing.T) {
	w, r := socketPair(t)
	rawSend(t, w, pingWith("A", 1))
	rawSend(t, w, pingWith("B", 1), namedFile(t, "B1"))
	w.CloseWrite()
	env, files, _, err := NewReader(r).ReadEnvelope(envelope.MaxEnvelopeBytes, jsonDecode)
	if !errors.Is(err, ErrMissingFDs) {
		t.Fatalf("%s accepted with %d files (err %v); want ErrMissingFDs at A", env.ID, len(files), err)
	}
}

// A line without descriptors next to one with them, either order, pairs
// right (the merge side differs by platform).
func TestReader_PlainLineBesideAnFDLine(t *testing.T) {
	w, r := socketPair(t)
	rawSend(t, w, pingWith("A", 0))
	rawSend(t, w, pingWith("B", 1), namedFile(t, "B1"))
	rawSend(t, w, pingWith("C", 0))
	w.CloseWrite()
	rd := NewReader(r)
	for _, want := range []struct {
		id string
		n  int
	}{{"A", 0}, {"B", 1}, {"C", 0}} {
		env, files, _, err := rd.ReadEnvelope(envelope.MaxEnvelopeBytes, jsonDecode)
		if err != nil || env.ID != want.id || len(files) != want.n {
			t.Fatalf("got %s with %d files, %v; want %s with %d", env.ID, len(files), err, want.id, want.n)
		}
		for _, f := range files {
			f.Close()
		}
	}
}

// More descriptors in one sendmsg than the control room: the truncation is
// reported before the line read with it is handed out.
func TestReader_TruncatedControlStopsTheLineReadWithIt(t *testing.T) {
	w, r := socketPair(t)
	var files []*os.File
	for i := 0; i <= envelope.MaxFDsPerEnvelope; i++ {
		files = append(files, devNull(t))
	}
	rawSend(t, w, pingWith("A", envelope.MaxFDsPerEnvelope), files...)
	w.CloseWrite()
	rd := NewReader(r)
	if err := rd.Peek(); !errors.Is(err, ErrTruncatedControl) {
		t.Fatalf("Peek = %v, want ErrTruncatedControl", err)
	}
	if line, err := rd.ReadLine(envelope.MaxEnvelopeBytes); !errors.Is(err, ErrTruncatedControl) {
		t.Fatalf("ReadLine = %q, %v; want ErrTruncatedControl", line, err)
	}
}

// A line that is not JSON says it carries nothing: a descriptor with it is
// a protocol error, not left for the next line.
func TestReader_UndecodableLineWithADescriptor(t *testing.T) {
	w, r := socketPair(t)
	if err := WriteLine(w, []byte("not json\n"), namedFile(t, "X")); err != nil {
		t.Fatal(err)
	}
	rawSend(t, w, pingWith("B", 0))
	w.CloseWrite()
	_, _, _, err := NewReader(r).ReadEnvelope(envelope.MaxEnvelopeBytes, jsonDecode)
	if !errors.Is(err, ErrUnclaimedFDs) {
		t.Fatalf("err = %v, want ErrUnclaimedFDs", err)
	}
}

// A line with descriptors that starts in a read together with lines
// before it: none of them goes out until all are read and counted.
func TestReader_ReadWithDescriptorsGoesOutWhole(t *testing.T) {
	w, r := socketPair(t)
	// Underattach in one write: A says 1, B says 1, only one descriptor.
	a, _ := Line(pingWith("A", 1))
	b, _ := Line(pingWith("B", 1))
	if err := WriteLine(w, append(a, b...), namedFile(t, "only")); err != nil {
		t.Fatal(err)
	}
	w.CloseWrite()
	rd := NewReader(r)
	if line, err := rd.ReadLine(envelope.MaxEnvelopeBytes); !errors.Is(err, ErrMissingFDs) {
		t.Fatalf("first line %q handed out (err %v); want ErrMissingFDs before A", line, err)
	}
}
