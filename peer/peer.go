// Package peer holds who is on the other end of a message: the sender's
// identity as the unix-socket layer (transport) reads it from
// the kernel and as the agent records it on a session. It is a leaf package
// so transport can carry a sender without importing internal/session.
package peer

// SenderEndpoint describes one entity on the sender side of a session.
//
// ChannelID is the per-call machine key of the sending channel (chat_id
// for Telegram). It comes from the envelope's From.Channel, which the
// gateway stamps (senderFromEnvelopeOrCtx), or from the peer credential
// when the envelope names no sender (transport.SenderFromCtx), and dispatch
// uses it when it builds session.Channel.ChannelID. It is not persisted:
// channels[].channel_id in meta.json is what is on disk. The name mirrors
// session.Channel.ChannelID because with one channel per session the two
// values are equal.
type SenderEndpoint struct {
	ID        string `json:"id"`
	Display   string `json:"display,omitempty"`
	Channel   string `json:"-"` // in-memory only; channel module name (e.g. "telegram", "cli") from Via.Channel
	ChannelID string `json:"-"` // in-memory only; channels[].channel_id is the on-disk SoT
}
