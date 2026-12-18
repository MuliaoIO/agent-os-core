package agentclient

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

// TestReadEnvelopeLine_BasicLine confirms the happy path: line +
// '\n' returns the line bytes minus the newline.
func TestReadEnvelopeLine_BasicLine(t *testing.T) {
	r := bytes.NewBufferString(`{"k":"v"}` + "\n")
	got, err := ReadEnvelopeLine(r, 1024)
	if err != nil {
		t.Fatalf("ReadEnvelopeLine: %v", err)
	}
	if string(got) != `{"k":"v"}` {
		t.Errorf("got %q, want %q", got, `{"k":"v"}`)
	}
}

// TestReadEnvelopeLine_EOFWithoutNewline confirms a line without a
// trailing newline followed by EOF still surfaces the partial
// content. Real agents always send '\n'; this case covers the
// "peer closed early" scenario.
func TestReadEnvelopeLine_EOFWithoutNewline(t *testing.T) {
	r := bytes.NewBufferString(`partial`)
	got, err := ReadEnvelopeLine(r, 1024)
	if err != nil {
		t.Fatalf("ReadEnvelopeLine: %v", err)
	}
	if string(got) != `partial` {
		t.Errorf("got %q, want %q", got, `partial`)
	}
}

// TestReadEnvelopeLine_TooLong verifies the cap is enforced:
// limit+1 bytes without a '\n' returns ErrEnvelopeLineTooLong.
func TestReadEnvelopeLine_TooLong(t *testing.T) {
	huge := strings.Repeat("A", 100)
	r := bytes.NewBufferString(huge) // no '\n'
	_, err := ReadEnvelopeLine(r, 50)
	if !errors.Is(err, ErrEnvelopeLineTooLong) {
		t.Fatalf("err = %v, want ErrEnvelopeLineTooLong", err)
	}
}

// TestReadEnvelopeLine_EmptyEOF verifies the zero-byte EOF case
// returns the underlying io.EOF without inventing a synthetic
// empty line.
func TestReadEnvelopeLine_EmptyEOF(t *testing.T) {
	r := bytes.NewBuffer(nil)
	_, err := ReadEnvelopeLine(r, 1024)
	if !errors.Is(err, io.EOF) {
		t.Fatalf("err = %v, want io.EOF", err)
	}
}
