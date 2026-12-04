package provider

import (
	"bufio"
	"io"
	"os"
	"time"
)

const (
	maxTurnRunes      = 2000
	recentPromptCount = 5

	historyReadBuffer   = 64 * 1024
	maxHistoryLineBytes = 1024 * 1024
)

// Reasons why a session has the class "excluded".
const (
	ExcludedSubagent = "subagent"
	ExcludedHeadless = "headless"
)

// HistoryReport is a History with the facts of the read that History has no
// field for.
type HistoryReport struct {
	History History

	// ExcludedReason is ExcludedSubagent or ExcludedHeadless when
	// History.Class is "excluded". It is empty for the other classes.
	ExcludedReason string

	// BadLines counts the lines that are not a JSON object of the expected
	// shape: malformed, empty, or above the 1 MiB line cap.
	BadLines int

	// UnknownLines counts the JSON lines of a type that the reader does not
	// use.
	UnknownLines int
}

// PromptWindow keeps the first prompt and the last recentPromptCount
// prompts, oldest first, each prompt one time.
type PromptWindow struct {
	turns []Turn
	count int
}

// Add puts turn at the end of the window.
func (w *PromptWindow) Add(turn Turn) {
	w.count++

	if len(w.turns) > recentPromptCount {
		oldestRecent := 1
		w.turns = append(w.turns[:oldestRecent], w.turns[oldestRecent+1:]...)
	}
	w.turns = append(w.turns, turn)
}

// Turns returns the prompts that the window kept.
func (w *PromptWindow) Turns() []Turn {
	return w.turns
}

// Count returns the number of prompts that the window got.
func (w *PromptWindow) Count() int {
	return w.count
}

// CutTurn returns a turn with text cut to maxTurnRunes runes.
func CutTurn(text string, at time.Time) Turn {
	turn := Turn{At: at, Text: text}

	runes := 0
	for offset := range text {
		if runes == maxTurnRunes {
			turn.Text = text[:offset]
			turn.Truncated = true
			break
		}
		runes++
	}
	return turn
}

// ReadHistoryLines calls visit with each line of the file at path, in file
// order. A line above maxHistoryLineBytes comes as an empty line: its JSON
// parse fails, the caller counts it as a bad line, and the read continues.
//
// It returns an error only when the file cannot be read.
func ReadHistoryLines(path string, visit func(line []byte)) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()

	reader := bufio.NewReaderSize(file, historyReadBuffer)

	for {
		line, err := readHistoryLine(reader)
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		visit(line)
	}
}

// readHistoryLine returns the next line with no line end. bufio.Scanner
// stops at a line above its buffer, so the line is put together from the
// fragments of bufio.Reader.
func readHistoryLine(reader *bufio.Reader) ([]byte, error) {
	var line []byte
	hasFragment := false
	oversized := false

	for {
		fragment, isPrefix, err := reader.ReadLine()
		if err != nil {
			if hasFragment {
				return line, nil
			}
			return nil, err
		}
		hasFragment = true

		oversized = oversized || len(line)+len(fragment) > maxHistoryLineBytes
		if oversized {
			line = nil
		} else {
			line = append(line, fragment...)
		}

		if !isPrefix {
			return line, nil
		}
	}
}
