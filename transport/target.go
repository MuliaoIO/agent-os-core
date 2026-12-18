package transport

// Target is one channel a conversation is bound to (its name and chat id).
// Nothing is sent to it from the agent: what the agent says goes into the
// owner's inbox, and the gateway sends it on to the chat (Telegram).
type Target struct {
	Channel   string
	ChannelID string
}
