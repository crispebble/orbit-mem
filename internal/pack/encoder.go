package pack

import (
	"context"
	"errors"
	"strings"
	"unicode"
)

// Encoder makes the vectors of texts. It is used by one goroutine at a time.
type Encoder interface {
	// Encode gives the vector of text in the form of internal/sparse, never nil without an error; it is empty
	// when no word of the text counts. When ctx ends first, the error is that of ctx. The text of an error may
	// be stored and shown: it never holds text or anything the program that makes the vectors said about it.
	// After an error the Encoder may be of no use any more.
	Encode(ctx context.Context, text string) ([]byte, error)
	// Close ends the encoder and waits until it is gone.
	Close() error
}

// ErrEncoder is the error of a fill whose encoder does not work, whatever the memory.
var ErrEncoder = errors.New("pack: the encoder does not work")

// encoderError keeps what the encoder said apart from what went wrong. The encoder is a program that has read the
// texts of memories, so its words can hold them.
type encoderError struct {
	reason  string
	words   string // the encoder's own, unchecked
	refused bool   // the encoder answered that it cannot do this text, and goes on working
}

func (e *encoderError) Error() string { return "pack: " + e.reason }

// refused says whether err is the answer of an encoder that a text cannot be encoded. Every other error means that the
// encoder is of no use any more, an error that is not from this package too: nothing says how long it took.
func refused(err error) bool {
	var e *encoderError
	return errors.As(err, &e) && e.refused
}

// maxWords is how much of what the encoder said is kept, in bytes.
const maxWords = 500

// faultText is err with what the encoder said, on one line. Use it only for an encoder that was given no text of a
// memory: one that did not start, or failed at the self check text of the pack.
func faultText(err error) string {
	text := strings.TrimPrefix(err.Error(), "pack: ")
	var e *encoderError
	if !errors.As(err, &e) {
		return text
	}
	words := strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(e.words, ""))
	if words = strings.Join(strings.Fields(words), " "); words == "" {
		return text
	}
	if len(words) > maxWords {
		words = strings.ToValidUTF8(words[:maxWords], "")
	}
	return text + ": " + words
}
