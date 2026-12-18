package transport

import (
	"io"

	"github.com/MuliaoIO/agent-os-core/envelope"
)

// connreply.go — writing one envelope on a connection outside the frame
// pump (the pump writes its own replies).

// WriteEnvelope writes one NDJSON-framed envelope.
//
// Exported twin of the pump's internal writer, so a caller that writes on
// a connection itself frames its envelopes with the SAME code the normal
// reply path uses. A second framing implementation is how a trailing newline goes
// missing on one path only.
func WriteEnvelope(w io.Writer, env envelope.Envelope) error {
	return writeEnvelope(w, env)
}
