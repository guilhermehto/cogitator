package records

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/guilhermehto/cogitator/internal/provider"
)

// SearchQuery selects the rows of a search.
type SearchQuery struct {
	// Terms are the words to find. A session matches when it holds each term
	// in one field at least, as a substring, with no regard to case. No term
	// gives no row.
	Terms []string
	// Limit is the most rows to return. Zero, and each value above MaxRows,
	// gives MaxRows.
	Limit int
}

// SearchRow is the row of a session that a search found.
type SearchRow struct {
	Row
	// Score is the sum, for each term, of the weights of the fields that hold
	// that term.
	Score int `json:"score"`
	// Matched names the fields that hold a term, heaviest first.
	Matched []string `json:"matched"`
}

// searchField is one text of a session that a search reads. A term in a field
// that says what the session is for weighs more than a term in its talk.
type searchField struct {
	name   string
	weight int
	text   string
}

// searchFields returns the texts of rec in lower case, heaviest first. The
// task and the purpose are the ones that the row of rec shows, so a search
// finds a session by the task that it inherits.
func searchFields(rec Record, shown intent) []searchField {
	fields := []searchField{
		{name: "task.id", weight: 8, text: shown.task.ID},
		{name: "task.title", weight: 8, text: shown.task.Title},
		{name: "purpose", weight: 6, text: shown.purpose},
		{name: "name", weight: 5, text: rec.Name},
		{name: "branch", weight: 5, text: rec.Branch},
		{name: "repos", weight: 5, text: strings.Join(repoNames(rec.Repos), "\n")},
		{name: "workspace", weight: 5, text: rec.Workspace},
		{name: "workspace_session", weight: 5, text: rec.WorkspaceSession},
		{name: "title", weight: 4, text: rec.Title},
		{name: "first_prompt", weight: 3, text: rec.Prompts.First.Text},
		{name: "recent_prompts", weight: 2, text: strings.Join(promptsAfterFirst(rec.Prompts), "\n")},
		{name: "last_reply", weight: 1, text: rec.LastReply.Text},
	}

	for i := range fields {
		fields[i].text = strings.ToLower(fields[i].text)
	}
	return fields
}

// repoNames returns the base name of each repository. The path above it is
// the same for most sessions of a machine, so it tells nothing about one.
func repoNames(repos []string) []string {
	names := make([]string, 0, len(repos))
	for _, repo := range repos {
		names = append(names, filepath.Base(repo))
	}
	return names
}

// promptsAfterFirst returns the texts of the recent prompts with no copy of
// the first prompt, which has a field and a weight of its own.
func promptsAfterFirst(prompts Prompts) []string {
	isFirst := func(turn provider.Turn) bool {
		return turn.At.Equal(prompts.First.At) && turn.Text == prompts.First.Text
	}

	var texts []string
	for _, turn := range prompts.Recent {
		if !isFirst(turn) {
			texts = append(texts, turn.Text)
		}
	}
	return texts
}

// scoreFields returns the score of fields for terms and the names of the
// fields that hold a term. found is false when one term is in no field.
func scoreFields(fields []searchField, terms []string) (score int, matched []string, found bool) {
	holdsTerm := make([]bool, len(fields))
	for _, term := range terms {
		termFound := false
		for i, field := range fields {
			if strings.Contains(field.text, term) {
				score += field.weight
				holdsTerm[i] = true
				termFound = true
			}
		}

		if !termFound {
			return 0, nil, false
		}
	}

	for i, field := range fields {
		if holdsTerm[i] {
			matched = append(matched, field.name)
		}
	}
	return score, matched, true
}

// searchTerms returns terms in lower case with no empty term.
func searchTerms(terms []string) []string {
	var cleaned []string
	for _, term := range terms {
		term = strings.ToLower(strings.TrimSpace(term))
		if term != "" {
			cleaned = append(cleaned, term)
		}
	}
	return cleaned
}

// searchHit is a record that holds each term of a search.
type searchHit struct {
	rec     Record
	score   int
	matched []string
}

// Search returns the rows of the sessions that hold each term of query, best
// first. Sessions with the same score are newest first. It reads the full
// stored text of each record, not the cut text of its row.
func (s Sessions) Search(query SearchQuery) []SearchRow {
	terms := searchTerms(query.Terms)
	if len(terms) == 0 {
		return []SearchRow{}
	}

	var hits []searchHit
	for _, rec := range s.records {
		shown, _ := s.intentOf(rec)
		score, matched, found := scoreFields(searchFields(rec, shown), terms)
		if found {
			hits = append(hits, searchHit{rec: rec, score: score, matched: matched})
		}
	}

	slices.SortStableFunc(hits, func(a, b searchHit) int {
		return b.score - a.score
	})

	hits = hits[:min(len(hits), rowLimit(query.Limit))]

	rows := make([]SearchRow, 0, len(hits))
	for _, hit := range hits {
		rows = append(rows, SearchRow{Row: s.Row(hit.rec), Score: hit.score, Matched: hit.matched})
	}
	return rows
}
