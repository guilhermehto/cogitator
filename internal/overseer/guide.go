package overseer

import (
	_ "embed"
	"slices"
	"strings"
)

// The guide is in the binary, so its text always describes the commands of
// the build that prints it.
var (
	//go:embed templates/guide-intro.md
	guideIntro string
	//go:embed templates/guide-commands.md
	commandLines string
	//go:embed templates/guide-recall.md
	guideRecall string
	//go:embed templates/guide-standup.md
	guideStandup string
	//go:embed templates/guide-dispatch.md
	guideDispatch string
	//go:embed templates/guide-errors.md
	guideErrors string
	//go:embed templates/skill-stub.md
	skillStub string
)

type guideSection struct {
	name string
	text string
}

// guideSections lists the sections that `cogitator guide <name>` prints
// alone, in the order of the full guide.
func guideSections() []guideSection {
	return []guideSection{
		{"recall", guideRecall},
		{"standup", guideStandup},
		{"dispatch", guideDispatch},
		{"errors", guideErrors},
	}
}

// GuideSections returns the names of the sections of the guide.
func GuideSections() []string {
	sections := guideSections()
	names := make([]string, len(sections))
	for i, section := range sections {
		names[i] = section.name
	}
	return names
}

// Guide returns the full guide as markdown: the rules, the commands, the
// index of the sections, then each section.
func Guide() string {
	sectionIndex := "`cogitator guide <section>` prints one section alone: " + strings.Join(GuideSections(), ", ") + ".\n"

	parts := []string{guideIntro, "## Commands\n\n" + commandLines, sectionIndex}
	for _, section := range guideSections() {
		parts = append(parts, section.text)
	}
	return strings.Join(parts, "\n")
}

// GuideSection returns one section of the guide, and false when the guide
// has no section called name.
func GuideSection(name string) (string, bool) {
	sections := guideSections()
	found := slices.IndexFunc(sections, func(section guideSection) bool { return section.name == name })
	if found < 0 {
		return "", false
	}
	return sections[found].text, true
}

// CommandLines returns one markdown line for each command of the guide.
func CommandLines() string {
	return commandLines
}

// SkillStub returns the skill file that sends an agent to the guide. The
// same stub serves the overseer folder and each other session.
func SkillStub() string {
	return skillStub
}
