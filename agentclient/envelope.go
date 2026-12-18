package agentclient

import (
	"bufio"
	"errors"
	"io"
)

// ErrEnvelopeLineTooLong signals a peer wrote more than the
// configured cap before terminating the line with '\n'. Use
// envelope.MaxEnvelopeBytes as the limit.
var ErrEnvelopeLineTooLong = errors.New("agentclient: ndjson line exceeds cap")

// ReadEnvelopeLine reads bytes from r until '\n' or limit, whichever comes
// first, and returns the line without the trailing '\n'. It tolerates EOF
// without a newline when at least one byte was read (a peer that closes
// before flushing the newline still surfaces the partial line), and returns
// ErrEnvelopeLineTooLong when limit is exceeded before a '\n' arrives.
//
// A fresh bufio.Reader is allocated per call: every caller does one request
// and one reply per connection. A caller that pipelines envelopes on one
// connection would need a *bufio.Reader-shaped API instead.
//
// limit is a CAP, not an allocation size: the I/O buffer is small and fixed
// and the returned line grows lazily from 512 bytes, so reading a tiny pong
// never allocates the full limit and only a line approaching it pays for it
// — which is what lets MaxEnvelopeBytes be 64 MiB. Mirrors the daemon's
// readLineWithCap (dispatch.go).
func ReadEnvelopeLine(r io.Reader, limit int) ([]byte, error) {
	br := bufio.NewReaderSize(r, readEnvelopeIOBuffer)
	out := make([]byte, 0, 512)
	for {
		b, err := br.ReadByte()
		if err != nil {
			// Tolerate a missing trailing newline at EOF only when we
			// got SOMETHING (peer closed before flushing '\n').
			if errors.Is(err, io.EOF) && len(out) > 0 {
				return out, nil
			}
			return nil, err
		}
		if b == '\n' {
			return out, nil
		}
		if len(out) >= limit {
			return nil, ErrEnvelopeLineTooLong
		}
		out = append(out, b)
	}
}

// readEnvelopeIOBuffer is the fixed bufio I/O buffer size for
// ReadEnvelopeLine — decoupled from the (much larger) line-length cap so
// the cap never dictates an eager allocation. 64 KiB amortises syscalls
// without holding a large per-call buffer.
const readEnvelopeIOBuffer = 64 << 10
