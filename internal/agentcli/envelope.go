package agentcli

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"

	"github.com/guilhermehto/cogitator/internal/agentfeed"
)

const envelopeSchema = 1

// class is the kind of outcome of a command. Its exit code tells a caller
// what to do next with no parse of the document.
type class string

const (
	classFailed      class = "failed"
	classUsage       class = "usage"
	classUnavailable class = "unavailable"
	classNotFound    class = "not_found"
	classAmbiguous   class = "ambiguous"
	classRefused     class = "refused"
	classRetry       class = "retry"
)

const exitOK = 0

var exitCodes = map[class]int{
	classFailed:      1,
	classUsage:       2,
	classUnavailable: 3,
	classNotFound:    4,
	classAmbiguous:   5,
	classRefused:     6,
	classRetry:       7,
}

type errorCode struct {
	name  string
	class class
}

var (
	codeInternal        = errorCode{"internal", classFailed}
	codeBadArgs         = errorCode{"bad_args", classUsage}
	codeUnknownHandle   = errorCode{"unknown_handle", classNotFound}
	codeAmbiguousHandle = errorCode{"ambiguous_handle", classAmbiguous}
)

const (
	retryNone        = "none"
	retrySameCommand = "same_command"
)

// failure is the error of a command. Message and Hint are fixed text of this
// package or text of the command line: they never hold session text.
type failure struct {
	code       errorCode
	message    string
	hint       string
	candidates []any
	// state tells what exists after an operation that failed part way.
	state map[string]any
}

func fail(code errorCode, message string) *failure {
	return &failure{code: code, message: message}
}

func (f *failure) withHint(hint string) *failure {
	f.hint = hint
	return f
}

func (f *failure) retry() string {
	if f.code.class == classRetry {
		return retrySameCommand
	}
	return retryNone
}

// okHeader starts each success document. A reply type embeds it and adds the
// payload keys of its command.
type okHeader struct {
	OK     bool                `json:"ok"`
	Schema int                 `json:"schema"`
	TUI    agentfeed.DialState `json:"tui"`
}

func ok(tui agentfeed.DialState) okHeader {
	return okHeader{OK: true, Schema: envelopeSchema, TUI: tui}
}

type errorEnvelope struct {
	OK     bool      `json:"ok"`
	Schema int       `json:"schema"`
	Error  errorBody `json:"error"`
}

type errorBody struct {
	Code       string         `json:"code"`
	Class      class          `json:"class"`
	Message    string         `json:"message"`
	Hint       string         `json:"hint"`
	Retry      string         `json:"retry"`
	Candidates []any          `json:"candidates"`
	State      map[string]any `json:"state"`
}

// respond writes the one JSON document of a command to stdout and returns the
// exit code. A failure also gets one line for a person on stderr.
func respond(stdout, stderr io.Writer, reply any, failed *failure) int {
	if failed == nil {
		return write(stdout, stderr, reply, exitOK)
	}

	fmt.Fprintf(stderr, "cogitator: %s (%s)\n", failed.message, failed.code.name)

	state := map[string]any{}
	maps.Copy(state, failed.state)

	document := errorEnvelope{
		Schema: envelopeSchema,
		Error: errorBody{
			Code:       failed.code.name,
			Class:      failed.code.class,
			Message:    failed.message,
			Hint:       failed.hint,
			Retry:      failed.retry(),
			Candidates: append([]any{}, failed.candidates...),
			State:      state,
		},
	}
	return write(stdout, stderr, document, exitCodes[failed.code.class])
}

func write(stdout, stderr io.Writer, document any, exitCode int) int {
	encoder := json.NewEncoder(stdout)
	// A hint names its placeholders with "<" and ">". The escaped form is
	// harder to read for the agent that must act on it.
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(document); err != nil {
		fmt.Fprintf(stderr, "cogitator: write the reply: %v\n", err)
		return exitCodes[classFailed]
	}
	return exitCode
}
