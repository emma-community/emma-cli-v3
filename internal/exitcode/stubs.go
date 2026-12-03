package exitcode

import (
	"os"

	"github.com/google/uuid"
)

// Inert declarations so that the tests of the new exit-code contract compile
// against the old behaviour. The fix commit replaces this file.

const (
	InterruptedSIGINT  = 130
	InterruptedSIGTERM = 143
	CodeAcceptStalled  = "ORDER_ACCEPT_STALLED"
	CodeNoUsableAnswer = "NO_USABLE_ANSWER"
)

type PendingError struct {
	Code    string
	Msg     string
	Details any
	Err     error
}

func (e *PendingError) Error() string { return e.Msg }
func (e *PendingError) Unwrap() error { return e.Err }

type Phase int

const (
	BeforeWrite Phase = iota
	Writing
	Waiting
)

type InterruptedError struct {
	Signal  os.Signal
	Phase   Phase
	OrderID uuid.UUID
	Msg     string
	Err     error
}

func (e *InterruptedError) Error() string { return e.Msg }
func (e *InterruptedError) Unwrap() error { return e.Err }

type Annotated struct {
	Err    error
	Extra  map[string]any
	Note   string
	Placed bool
}

func (e *Annotated) Error() string { return e.Err.Error() }
func (e *Annotated) Unwrap() error { return e.Err }

type NoAnswerError struct{ Err error }

func (e *NoAnswerError) Error() string { return e.Err.Error() }
func (e *NoAnswerError) Unwrap() error { return e.Err }

func NoWrite(error) bool { return false }
