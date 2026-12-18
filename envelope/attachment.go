// attachment.go owns the agent envelope's attachment schema: the
// MessageAttachment descriptor, its kind vocabulary (ResolvedKind) and the
// small MIME helpers the write path uses. Turning a message.in's
// attachments back into model input (BuildMessageInUser) is the history
// reader's job and lives in internal/history; this package does not import
// internal/llm.
//
// (Package-level overview lives in doc.go.)

package envelope

import (
	"encoding/json"
)

// MessageAttachment is one attachment carried on a message envelope.
// It is part of the envelope schema (a MessagePayload.Attachments
// element) and is referenced across the agent runtime, channels, and
// gateway.
//
// Path is the holder's current absolute path to the file.
//   - Path MAY be empty for ProviderRef-only re-reference flows
//     (e.g. Telegram `tg:<file_id>` zero-byte re-send): no local
//     file exists, the adapter routes through ProviderRef.
//   - MUST be updated whenever the file is moved or copied. Any
//     holder that relocates the file is responsible for rewriting
//     Path before passing the envelope on. Violation = bug.
//
// Path is NOT validated by the schema layer; adapters that consume
// outbound Path (e.g. the Telegram adapter) MUST run their own
// topology / symlink / cross-envelope checks before opening the file.
type MessageAttachment struct {
	Name         string `json:"name"`
	Size         int64  `json:"size"`
	Mime         string `json:"mime,omitempty"`
	Sha256       string `json:"sha256"`
	OriginalName string `json:"original_name,omitempty"`
	ProviderRef  string `json:"provider_ref,omitempty"`
	// Path is the holder's current absolute path to the file.
	// MUST be updated whenever the file is moved or copied.
	Path string `json:"path,omitempty"`
	// Kind annotates the sender-side intent for this attachment
	// when the originating channel exposes it. v0.1 vocabulary:
	//   "photo"    — Telegram Photo / sender intent "send as image"
	//   "document" — Telegram Document / sender intent "send as file"
	//   "voice"    — Telegram Voice note (OGG/Opus)
	//   "audio"    — Telegram Audio (music / non-voice)
	//   "video"    — Telegram Video
	// Empty (unset) means the channel did not surface intent; consumers
	// MUST fall back to mime-based heuristics for backward compat (e.g.
	// cli / older events.jsonl replay).
	Kind AttachmentKind `json:"kind,omitempty"`
	// Content is not part of the envelope: it is the receiving agent's own
	// frozen snapshot of what the model is given for this file, and belongs
	// only in that agent's own events.jsonl (message.in rows). It must not
	// appear on the wire: only the receiver writes it, and a value that came
	// on the wire is dropped before the freeze (#4479). The receiving agent
	// writes it at message.in time (internal/agent messagein_freeze*.go) from
	// the then-current llm.Capabilities, and only the history rebuild reads
	// it back (internal/history BuildMessageInUser). Three shapes:
	//
	//   - empty / absent: no typed content (not an image or audio file, the
	//     model takes neither, over the inline cap, the read failed, or a
	//     row written before the field existed);
	//   - image: {"type":"image","data":"<base64>","mime_type":"image/…"},
	//     plus "resized":true,"resized_width":N,"resized_height":N when
	//     the freeze step downscaled it. The first three fields are
	//     llm.ImageContent's own JSON; the resize fields are the freeze
	//     step's marker;
	//   - audio: {"type":"audio","data":"<base64>","format":"wav"|"mp3"|…},
	//     llm.AudioContent's own JSON (format from AudioMimeToFormat).
	//
	// The rebuild treats an unknown type or bad JSON as "no typed content"
	// and falls back to the path-text placeholder; it MUST NOT re-decide
	// from the current Capabilities. See BuildMessageInUser godoc for the
	// write-time-snapshot contract and the OpenClaw
	// pruneProcessedHistoryImages anti-pattern this defends against.
	Content json.RawMessage `json:"content,omitempty"`
	// NotShown says why the file was deliberately not given to the model
	// inline although the model could have taken it (today: too big,
	// "73 MB, over the 50 MB inline limit"). Written with Content at
	// message.in time; the placeholder line carries it so the model knows
	// it has not seen the file. Empty for everything else. Like Content,
	// a value that came on the wire is dropped (#4479).
	NotShown string `json:"not_shown,omitempty"`
	// Width / Height are an image's or video's size in pixels as it is
	// displayed (EXIF orientation already applied), recorded so a page can
	// reserve the box before the file loads. A hint, not a checked fact:
	// both set or both 0 (unknown), and nothing on the server acts on
	// them. Who measured: the owner's browser for the owner's uploads,
	// Telegram for Telegram media, the sending agent for an agent's files.
	Width  int `json:"width,omitempty"`
	Height int `json:"height,omitempty"`
}

// MaxAttachmentDim bounds each of an attachment's Width / Height: no real
// image or video is wider or taller.
const MaxAttachmentDim = 65535

// LayoutDims returns an attachment's width and height when they are
// usable for layout — both whole numbers from 1 to MaxAttachmentDim —
// and 0, 0 (unknown) otherwise. The pair is a hint stored as whoever
// measured the file wrote it, so every reader that hands it on to a page
// passes it through here: the page sees a usable pair or none.
func LayoutDims(w, h int) (int, int) {
	if w < 1 || h < 1 || w > MaxAttachmentDim || h > MaxAttachmentDim {
		return 0, 0
	}
	return w, h
}

// isImageMime reports whether mime is a non-empty image/* family
// string. Empty mime is treated as non-image on purpose so the
// placeholder path stays safe when an upstream forgot to set Mime.
func isImageMime(mime string) bool {
	if mime == "" {
		return false
	}
	if slash := indexByte(mime, '/'); slash > 0 {
		return mime[:slash] == "image"
	}
	return false
}

// AudioMimeToFormat maps an audio/* MIME type to the wire-level
// `format` enum string accepted by the OpenAI `input_audio` content
// block. Used by the freeze layer at message.in write time to
// produce the audio content's format alongside the raw bytes.
//
// v0.1 whitelist (covers Telegram voice + common attachment kinds):
//
//	audio/ogg         (incl. "audio/ogg; codecs=opus")  -> "ogg"
//	audio/mpeg                                          -> "mp3"
//	audio/wav | audio/x-wav | audio/wave                -> "wav"
//	audio/mp4 | audio/m4a | audio/x-m4a                 -> "m4a"
//
// Anything outside the whitelist returns "" — the freeze layer
// treats that as "don't emit typed AudioContent; fall back to the
// placeholder text path" so unknown formats don't get smuggled into
// wire bytes that the LLM transport would reject.
func AudioMimeToFormat(mime string) string {
	if mime == "" {
		return ""
	}
	// Strip parameters ("; codecs=opus", "; charset=utf-8", ...).
	core := mime
	if semi := indexByte(mime, ';'); semi > 0 {
		core = mime[:semi]
	}
	// MIME types are case-insensitive; the Telegram adapter already
	// lowercases but defence-in-depth here.
	core = lowerASCII(core)
	switch core {
	case "audio/ogg":
		return "ogg"
	case "audio/mpeg":
		return "mp3"
	case "audio/wav", "audio/x-wav", "audio/wave":
		return "wav"
	case "audio/mp4", "audio/m4a", "audio/x-m4a":
		return "m4a"
	}
	return ""
}

// lowerASCII returns s with ASCII A-Z folded to a-z. Local helper
// to avoid pulling strings.ToLower's broader Unicode tables for the
// MIME-only call sites here.
func lowerASCII(s string) string {
	b := make([]byte, len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		b[i] = c
	}
	return string(b)
}

// indexByte is a local mini-helper to avoid importing strings only
// for one call.
func indexByte(s string, c byte) int {
	for i := 0; i < len(s); i++ {
		if s[i] == c {
			return i
		}
	}
	return -1
}

// AttachmentKind classifies the sender-side intent for an attachment
// (a typed discriminator, like session.DeliveryKind).
// The zero value "" is legal on the wire: ResolvedKind applies the
// backward-compat defaulting for it.
type AttachmentKind string

const (
	AttachmentPhoto    AttachmentKind = "photo"
	AttachmentDocument AttachmentKind = "document"
	AttachmentVoice    AttachmentKind = "voice"
	AttachmentAudio    AttachmentKind = "audio"
	AttachmentVideo    AttachmentKind = "video"
)

// ResolvedKind returns the effective attachment kind, applying the
// backward-compat rule for empty Kind: empty + image/* mime is
// treated as a "photo" intent (cli / older events.jsonl replay);
// empty + non-image mime keeps an empty resolved kind so the
// non-image fallback branch fires.
func ResolvedKind(a MessageAttachment) AttachmentKind {
	if a.Kind != "" {
		return a.Kind
	}
	if isImageMime(a.Mime) {
		return "photo"
	}
	return ""
}
