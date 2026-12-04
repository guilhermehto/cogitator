package records

import (
	"path/filepath"
	"strings"

	"github.com/guilhermehto/cogitator/internal/harness"
)

// Candidate is the short row of one session that an ambiguous handle names.
type Candidate struct {
	Handle    string         `json:"handle"`
	Dir       string         `json:"dir"`
	Name      string         `json:"name"`
	Purpose   string         `json:"purpose"`
	UpdatedAt string         `json:"updated_at"`
	Live      *CandidateLive `json:"live"`
}

// CandidateLive is the live state of a Candidate.
type CandidateLive struct {
	Group string `json:"group"`
}

// AmbiguousError reports a handle that names 2 or more live sessions.
type AmbiguousError struct {
	Candidates []Candidate
}

func (e *AmbiguousError) Error() string {
	return "records: handle names more than one live session"
}

// Resolve returns the record that handle names. A handle is
// <harness>:<session-id>, matched exactly, or an absolute directory. A
// directory names its one live session, else its newest record. Resolve never
// guesses: no match gives ErrNotFound, and a directory with 2 or more live
// sessions gives an *AmbiguousError.
func (s Sessions) Resolve(handle string) (Record, error) {
	if filepath.IsAbs(handle) {
		return s.resolveDir(handle)
	}

	kind, sessionID, _ := strings.Cut(handle, ":")
	key := Key{Harness: harness.Kind(kind), SessionID: sessionID}
	for _, rec := range s.records {
		if rec.Key() == key {
			return rec, nil
		}
	}
	return Record{}, ErrNotFound
}

func (s Sessions) resolveDir(dir string) (Record, error) {
	canonical, err := canonicalDir(dir)
	if err != nil {
		return Record{}, ErrNotFound
	}

	var inDir, runNow []Record
	for _, rec := range s.records {
		if rec.Dir != canonical {
			continue
		}

		inDir = append(inDir, rec)
		if _, live := s.live[rec.Key()]; live {
			runNow = append(runNow, rec)
		}
	}

	switch {
	case len(runNow) > 1:
		return Record{}, &AmbiguousError{Candidates: s.candidates(runNow)}
	case len(runNow) == 1:
		return runNow[0], nil
	case len(inDir) > 0:
		return inDir[0], nil
	}
	return Record{}, ErrNotFound
}

func (s Sessions) candidates(recs []Record) []Candidate {
	candidates := make([]Candidate, 0, len(recs))
	for _, rec := range recs {
		candidates = append(candidates, CandidateOf(s.Row(rec)))
	}
	return candidates
}

// CandidateOf returns the short row of a session, for the candidates of an
// error.
func CandidateOf(row Row) Candidate {
	candidate := Candidate{
		Handle:    row.Handle,
		Dir:       row.Dir,
		Name:      row.Name,
		Purpose:   row.Purpose,
		UpdatedAt: row.UpdatedAt,
	}
	if row.Live != nil {
		candidate.Live = &CandidateLive{Group: row.Live.Group}
	}
	return candidate
}
