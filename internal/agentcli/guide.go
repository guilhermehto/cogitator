package agentcli

import (
	"fmt"
	"strings"

	"github.com/guilhermehto/cogitator/internal/overseer"
)

func guideUsage() string {
	return "usage: cogitator guide [" + strings.Join(overseer.GuideSections(), "|") + "] [--skill]"
}

// Guide runs `cogitator guide` and returns the exit code. The guide is text
// for an agent to read, so this command prints markdown and no JSON document.
func (c CLI) Guide(args []string) int {
	text, problem := guideText(args)
	if problem != "" {
		fmt.Fprintf(c.Stderr, "cogitator: %s\n%s\n", problem, guideUsage())
		return exitCodes[classUsage]
	}

	fmt.Fprint(c.Stdout, text)
	return exitOK
}

// guideText returns the text that args ask for, or what is wrong with args.
func guideText(args []string) (text, problem string) {
	flags := newFlagSet()
	asSkill := flags.Bool("skill", false, "print the skill file that sends an agent to the guide")

	words, err := parseArgs(flags, args)
	if err != nil {
		return "", err.Error()
	}

	switch {
	case len(words) > 1:
		return "", "guide takes one section at most"
	case *asSkill && len(words) > 0:
		return "", "--skill takes no section"
	case *asSkill:
		return overseer.SkillStub(), ""
	case len(words) == 0:
		return overseer.Guide(), ""
	}

	section, found := overseer.GuideSection(words[0])
	if !found {
		return "", "the guide has no section " + words[0]
	}
	return section, ""
}
