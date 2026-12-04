package control_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/guilhermehto/cogitator/internal/agentfeed"
	"github.com/guilhermehto/cogitator/internal/control"
	"github.com/guilhermehto/cogitator/internal/harness"
	"github.com/guilhermehto/cogitator/internal/records"
	"github.com/guilhermehto/cogitator/internal/settings"
	"github.com/guilhermehto/cogitator/internal/workspace"
)

// placeSite is a cogitator config with four repositories, two of which have
// the base name "api", and the roots of its worktrees and workspaces.
type placeSite struct {
	cfg settings.Config

	api, legacyAPI, web, docs   string
	worktreeRoot, workspaceRoot string
}

func newPlaceSite(t *testing.T) placeSite {
	t.Helper()

	base := sessionDir(t)
	site := placeSite{
		api:           filepath.Join(base, "src", "api"),
		legacyAPI:     filepath.Join(base, "legacy", "api"),
		web:           filepath.Join(base, "src", "web"),
		docs:          filepath.Join(base, "src", "docs"),
		worktreeRoot:  filepath.Join(base, "worktrees"),
		workspaceRoot: filepath.Join(base, "workspaces"),
	}

	for _, repo := range []string{site.api, site.legacyAPI, site.web, site.docs} {
		if err := os.MkdirAll(repo, 0o700); err != nil {
			t.Fatal(err)
		}
		site.cfg.Repos = append(site.cfg.Repos, settings.RepoConfig{Path: repo})
	}
	site.cfg.DefaultHarness = string(harness.KindClaudeCode)
	site.cfg.WorktreeRoot = site.worktreeRoot
	site.cfg.WorkspaceRoot = site.workspaceRoot
	return site
}

func (site placeSite) withDefaultHarness(kind string) settings.Config {
	cfg := site.cfg
	cfg.DefaultHarness = kind
	return cfg
}

func workspaceOf(name string, repos ...string) workspace.Workspace {
	named := workspace.Workspace{Name: name}
	for _, repo := range repos {
		named.Members = append(named.Members, workspace.MemberRepo{Path: repo})
	}
	return named
}

// candidateNames returns the repository or the workspace name of each
// candidate of a placement error.
func candidateNames(t *testing.T, failed *agentfeed.OpError) []string {
	t.Helper()

	var names []string
	for _, encoded := range failed.Candidates {
		var candidate struct {
			Repo string `json:"repo"`
			Name string `json:"name"`
		}
		if err := json.Unmarshal(encoded, &candidate); err != nil {
			t.Fatal(err)
		}
		names = append(names, candidate.Repo+candidate.Name)
	}
	return names
}

func TestPlace_PlansTheOnePlaceThatTheRequestNames(t *testing.T) {
	site := newPlaceSite(t)

	webWorktree := control.Plan{
		Name:    "PAY-12",
		Dir:     filepath.Join(site.worktreeRoot, "web-PAY-12"),
		Place:   records.Place{Kind: records.PlaceWorktree, Repos: []string{site.web}, Branch: "PAY-12"},
		Harness: harness.KindClaudeCode,
	}
	frontendSession := control.Plan{
		Name: "PAY-12",
		Dir:  filepath.Join(site.workspaceRoot, "frontend", "pay-12"),
		Place: records.Place{
			Kind:             records.PlaceWorkspace,
			Repos:            []string{site.web, site.docs},
			Branch:           "pay-12",
			Workspace:        "Frontend",
			WorkspaceSession: "PAY-12",
		},
		Harness: harness.KindClaudeCode,
	}
	frontend := workspaceOf("Frontend", site.web, site.docs)
	platform := workspaceOf("Platform", site.web, site.docs, site.api)

	tests := []struct {
		name       string
		workspaces []workspace.Workspace
		request    control.PlaceRequest
		want       control.Plan
	}{
		{
			name:    "one repository by its base name is a worktree on a branch of the name",
			request: control.PlaceRequest{Name: "PAY-12", Repos: []string{"web"}},
			want:    webWorktree,
		},
		{
			name:    "an absolute path with a trailing slash names the same repository",
			request: control.PlaceRequest{Name: "PAY-12", Repos: []string{site.web + "/"}},
			want:    webWorktree,
		},
		{
			name:       "one repository is a worktree also when a workspace has it",
			workspaces: []workspace.Workspace{frontend},
			request:    control.PlaceRequest{Name: "PAY-12", Repos: []string{"web", site.web}},
			want:       webWorktree,
		},
		{
			name:    "the branch of the request is the branch of the worktree",
			request: control.PlaceRequest{Name: "PAY-12", Repos: []string{"web"}, Branch: "fix/tokens"},
			want: control.Plan{
				Name:    "PAY-12",
				Dir:     filepath.Join(site.worktreeRoot, "web-fix", "tokens"),
				Place:   records.Place{Kind: records.PlaceWorktree, Repos: []string{site.web}, Branch: "fix/tokens"},
				Harness: harness.KindClaudeCode,
			},
		},
		{
			name:       "two repositories go to the one workspace with exactly those members",
			workspaces: []workspace.Workspace{platform, frontend},
			request:    control.PlaceRequest{Name: "PAY-12", Repos: []string{"docs", "web"}},
			want:       frontendSession,
		},
		{
			name:       "a workspace by its name needs no repository",
			workspaces: []workspace.Workspace{platform, frontend},
			request:    control.PlaceRequest{Name: "PAY-12", Workspace: "Frontend"},
			want:       frontendSession,
		},
		{
			name:       "a workspace by its name takes a part of its members",
			workspaces: []workspace.Workspace{platform, frontend},
			request:    control.PlaceRequest{Name: "PAY-12", Workspace: "Frontend", Repos: []string{"docs"}},
			want:       frontendSession,
		},
		{
			name:    "the harness of the request wins over the default harness",
			request: control.PlaceRequest{Name: "PAY-12", Repos: []string{"web"}, Harness: "codex", HasPrompt: true},
			want: control.Plan{
				Name:    "PAY-12",
				Dir:     webWorktree.Dir,
				Place:   webWorktree.Place,
				Harness: harness.KindCodex,
			},
		},
		{
			name:    "a harness that takes no first prompt starts a session with no prompt",
			request: control.PlaceRequest{Name: "PAY-12", Repos: []string{"web"}, Harness: "omp"},
			want: control.Plan{
				Name:    "PAY-12",
				Dir:     webWorktree.Dir,
				Place:   webWorktree.Place,
				Harness: harness.KindOmp,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			plan, failed := control.Place(site.cfg, tt.workspaces, tt.request)
			if failed != nil {
				t.Fatalf("Place gave the error %+v", failed)
			}
			if !reflect.DeepEqual(plan, tt.want) {
				t.Errorf("plan = %+v\nwant   %+v", plan, tt.want)
			}
		})
	}
}

func TestPlace_RefusesARequestThatDoesNotNameOnePlace(t *testing.T) {
	site := newPlaceSite(t)

	frontend := workspaceOf("Frontend", site.web, site.docs)
	docsSite := workspaceOf("Docs site", site.docs, site.web)
	platform := workspaceOf("Platform", site.web, site.docs, site.api)
	backend := workspaceOf("Backend", site.api, site.legacyAPI)

	tests := []struct {
		name           string
		cfg            settings.Config
		workspaces     []workspace.Workspace
		request        control.PlaceRequest
		wantCode       string
		wantClass      string
		wantCandidates []string
		wantHint       string
	}{
		{
			name:      "a repository that the config does not have",
			cfg:       site.cfg,
			request:   control.PlaceRequest{Name: "PAY-12", Repos: []string{"billing"}},
			wantCode:  control.CodeUnknownRepo,
			wantClass: agentfeed.ClassRefused,
		},
		{
			name:      "a part of the base name of a repository",
			cfg:       site.cfg,
			request:   control.PlaceRequest{Name: "PAY-12", Repos: []string{"we"}},
			wantCode:  control.CodeUnknownRepo,
			wantClass: agentfeed.ClassRefused,
		},
		{
			name:      "an absolute path that is not a configured repository",
			cfg:       site.cfg,
			request:   control.PlaceRequest{Name: "PAY-12", Repos: []string{filepath.Dir(site.web)}},
			wantCode:  control.CodeUnknownRepo,
			wantClass: agentfeed.ClassRefused,
		},
		{
			name:           "a base name that two repositories have",
			cfg:            site.cfg,
			request:        control.PlaceRequest{Name: "PAY-12", Repos: []string{"api"}},
			wantCode:       control.CodeAmbiguousRepo,
			wantClass:      agentfeed.ClassAmbiguous,
			wantCandidates: []string{site.api, site.legacyAPI},
		},
		{
			name:           "two repositories with no workspace of exactly those members",
			cfg:            site.cfg,
			workspaces:     []workspace.Workspace{platform, backend},
			request:        control.PlaceRequest{Name: "PAY-12", Repos: []string{"web", "docs"}},
			wantCode:       control.CodeNoWorkspace,
			wantClass:      agentfeed.ClassRefused,
			wantCandidates: []string{"Platform"},
			wantHint:       "cogitator workspaces create --name NAME --repo '" + site.web + "' --repo '" + site.docs + "'",
		},
		{
			name:           "two repositories with two workspaces of exactly those members",
			cfg:            site.cfg,
			workspaces:     []workspace.Workspace{frontend, platform, docsSite},
			request:        control.PlaceRequest{Name: "PAY-12", Repos: []string{"web", "docs"}},
			wantCode:       control.CodeAmbiguousWorkspace,
			wantClass:      agentfeed.ClassAmbiguous,
			wantCandidates: []string{"Frontend", "Docs site"},
		},
		{
			name:       "a workspace that does not exist",
			cfg:        site.cfg,
			workspaces: []workspace.Workspace{frontend},
			request:    control.PlaceRequest{Name: "PAY-12", Workspace: "Backend"},
			wantCode:   control.CodeUnknownWorkspace,
			wantClass:  agentfeed.ClassNotFound,
		},
		{
			name:           "a repository that is not a member of the named workspace",
			cfg:            site.cfg,
			workspaces:     []workspace.Workspace{frontend},
			request:        control.PlaceRequest{Name: "PAY-12", Workspace: "Frontend", Repos: []string{"web", site.api}},
			wantCode:       control.CodeRepoNotMember,
			wantClass:      agentfeed.ClassRefused,
			wantCandidates: []string{"Frontend"},
		},
		{
			name:      "no repository and no workspace",
			cfg:       site.cfg,
			request:   control.PlaceRequest{Name: "PAY-12"},
			wantCode:  control.CodeBadArgs,
			wantClass: agentfeed.ClassUsage,
		},
		{
			name:       "a branch for a session of a workspace",
			cfg:        site.cfg,
			workspaces: []workspace.Workspace{frontend},
			request:    control.PlaceRequest{Name: "PAY-12", Workspace: "Frontend", Branch: "fix/tokens"},
			wantCode:   control.CodeBadArgs,
			wantClass:  agentfeed.ClassUsage,
		},
		{
			name:      "no harness in the request and no default harness",
			cfg:       site.withDefaultHarness(""),
			request:   control.PlaceRequest{Name: "PAY-12", Repos: []string{"web"}},
			wantCode:  control.CodeNoHarness,
			wantClass: agentfeed.ClassRefused,
		},
		{
			name:      "a first prompt for a harness that takes none at launch",
			cfg:       site.cfg,
			request:   control.PlaceRequest{Name: "PAY-12", Repos: []string{"web"}, Harness: "omp", HasPrompt: true},
			wantCode:  control.CodeUnsupportedHarness,
			wantClass: agentfeed.ClassRefused,
		},
		{
			name:      "a first prompt for a default harness that takes none at launch",
			cfg:       site.withDefaultHarness("opencode"),
			request:   control.PlaceRequest{Name: "PAY-12", Repos: []string{"web"}, HasPrompt: true},
			wantCode:  control.CodeUnsupportedHarness,
			wantClass: agentfeed.ClassRefused,
		},
		{
			name:      "a harness that cogitator does not have",
			cfg:       site.cfg,
			request:   control.PlaceRequest{Name: "PAY-12", Repos: []string{"web"}, Harness: "vim"},
			wantCode:  control.CodeUnsupportedHarness,
			wantClass: agentfeed.ClassRefused,
		},
		{
			name:      "a name with two dots in sequence",
			cfg:       site.cfg,
			request:   control.PlaceRequest{Name: "a..b", Repos: []string{"web"}},
			wantCode:  control.CodeNameInvalid,
			wantClass: agentfeed.ClassUsage,
		},
		{
			name:      "no name",
			cfg:       site.cfg,
			request:   control.PlaceRequest{Repos: []string{"web"}},
			wantCode:  control.CodeNameInvalid,
			wantClass: agentfeed.ClassUsage,
		},
		{
			name:      "a name that only git refuses",
			cfg:       site.cfg,
			request:   control.PlaceRequest{Name: "pay.lock", Repos: []string{"web"}},
			wantCode:  control.CodeNameInvalid,
			wantClass: agentfeed.ClassUsage,
		},
		{
			name:      "a branch that cannot be a git branch",
			cfg:       site.cfg,
			request:   control.PlaceRequest{Name: "PAY-12", Repos: []string{"web"}, Branch: "fix tokens"},
			wantCode:  control.CodeNameInvalid,
			wantClass: agentfeed.ClassUsage,
		},
		{
			name:       "a name with no letter and no digit for a session of a workspace",
			cfg:        site.cfg,
			workspaces: []workspace.Workspace{frontend},
			request:    control.PlaceRequest{Name: "__", Workspace: "Frontend"},
			wantCode:   control.CodeNameInvalid,
			wantClass:  agentfeed.ClassUsage,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			plan, failed := control.Place(tt.cfg, tt.workspaces, tt.request)

			assertError(t, failed, tt.wantCode, tt.wantClass)
			if !reflect.DeepEqual(plan, control.Plan{}) {
				t.Errorf("plan = %+v, want no plan with an error", plan)
			}
			if got := candidateNames(t, failed); !slices.Equal(got, tt.wantCandidates) {
				t.Errorf("candidates = %v, want %v", got, tt.wantCandidates)
			}
			if !strings.Contains(failed.Hint, tt.wantHint) {
				t.Errorf("hint = %q, want it to contain %q", failed.Hint, tt.wantHint)
			}
		})
	}
}

func TestResolveRepo_ReturnsTheCanonicalPathOfTheOneRepository(t *testing.T) {
	site := newPlaceSite(t)

	for _, word := range []string{"docs", site.docs, site.docs + "/", filepath.Join(site.web, "..", "docs")} {
		repo, failed := control.ResolveRepo(site.cfg.Repos, word)
		if failed != nil || repo != site.docs {
			t.Errorf("ResolveRepo(%q) = %q, %+v, want %q", word, repo, failed, site.docs)
		}
	}
}
