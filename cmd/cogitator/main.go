package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"

	"github.com/charmbracelet/x/term"

	"github.com/guilhermehto/cogitator/internal/agentcli"
	"github.com/guilhermehto/cogitator/internal/agentfeed"
	"github.com/guilhermehto/cogitator/internal/agents"
	"github.com/guilhermehto/cogitator/internal/claudecode"
	"github.com/guilhermehto/cogitator/internal/codex"
	"github.com/guilhermehto/cogitator/internal/config"
	"github.com/guilhermehto/cogitator/internal/hookinstall"
	"github.com/guilhermehto/cogitator/internal/hookipc"
	"github.com/guilhermehto/cogitator/internal/installkit"
	"github.com/guilhermehto/cogitator/internal/launch"
	"github.com/guilhermehto/cogitator/internal/logging"
	"github.com/guilhermehto/cogitator/internal/omp"
	"github.com/guilhermehto/cogitator/internal/settings"
	"github.com/guilhermehto/cogitator/internal/setup"
	"github.com/guilhermehto/cogitator/internal/tmuxctl"
	"github.com/guilhermehto/cogitator/internal/tmuxinstall"
	"github.com/guilhermehto/cogitator/internal/ui"
	"github.com/guilhermehto/cogitator/internal/zellijinstall"
	"github.com/guilhermehto/cogitator/internal/zellijplugin"
)

var (
	version = "dev"
	commit  = ""
	date    = ""
)

// hookStdin is the hook payload on stdin, stamped with the multiplexer pane
// the harness runs in so sibling sessions in one directory stay apart.
func hookStdin() io.Reader {
	payload, err := io.ReadAll(os.Stdin)
	if err != nil {
		fmt.Fprintln(os.Stderr, fmt.Errorf("read hook payload: %w", err))
		os.Exit(1)
	}

	return bytes.NewReader(hookipc.StampPaneID(payload, ui.NewBackend().SelfPaneID()))
}

func codexHookStdin() io.Reader {
	terminal, err := os.Open("/dev/tty")
	if err != nil {
		return os.Stdin
	}
	defer terminal.Close()

	return hookStdin()
}

const (
	exitOK          = 0
	exitFailed      = 1
	exitUsage       = 2
	exitUnavailable = 3
)

type subcommand struct {
	name string
	run  func(args []string)
}

// subcommands lists every first word cogitator offers to a user. `<harness>-hook
// install` wires one harness and `hooks install` every harness found; the bare
// `<harness>-hook` forwards a hook event from stdin.
func subcommands() []subcommand {
	return []subcommand{
		{"pick", runPickCommand},
		{"next", runNextCommand},
		{"agents", runAgentsCommand},
		{"tmux", runTmuxCommand},
		{"zellij", runZellijCommand},
		{"setup", runSetupCommand},
		{"hooks", runHooksCommand},
		{"claude-hook", func(args []string) { installOrForwardHook(args, runClaudeHookInstall, claudecode.SendHook, hookStdin) }},
		{"codex-hook", func(args []string) { installOrForwardHook(args, runCodexHookInstall, codex.SendHook, codexHookStdin) }},
		{"omp-hook", func(args []string) { installOrForwardHook(args, runOmpHookInstall, omp.SendHook, hookStdin) }},
		{"sessions", runSessionsCommand},
		{"standup", runStandupCommand},
		{"jump", runJumpCommand},
		{"dispatch", runDispatchCommand},
		{"workspaces", runWorkspacesCommand},
		{"overseer", runOverseerCommand},
		{"guide", runGuideCommand},
	}
}

// hiddenSubcommands are routed but not listed: only a command line that
// cogitator wrote itself calls them.
func hiddenSubcommands() []subcommand {
	return []subcommand{
		{launch.HarnessExecCommand, runHarnessExecCommand},
	}
}

// program holds everything a command line can reach, so a test can route one
// without starting a TUI.
type program struct {
	subcommands []subcommand
	hidden      []subcommand
	stdout      io.Writer
	stderr      io.Writer
	// interactive reports whether stdin and stdout are both terminals.
	interactive func() bool
	tui         func(cfg *config.Config, logger *slog.Logger, version string, bell, debug bool) error
	status      func(cfg *config.Config, logger *slog.Logger) error
	demo        func(cfg *config.Config, logger *slog.Logger) error
}

func main() {
	cogitator := program{
		subcommands: subcommands(),
		hidden:      hiddenSubcommands(),
		stdout:      os.Stdout,
		stderr:      os.Stderr,
		interactive: stdioIsTerminal,
		tui:         ui.RunTUI,
		status:      ui.RunStatus,
		demo:        ui.RunDemo,
	}

	os.Exit(cogitator.run(os.Args[1:]))
}

func stdioIsTerminal() bool {
	return term.IsTerminal(os.Stdin.Fd()) && term.IsTerminal(os.Stdout.Fd())
}

// run routes one command line and returns the process exit code.
func (p program) run(args []string) int {
	// Route subcommands before parsing flags so bare subcommand names are not
	// misinterpreted as unknown flags.
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		return p.runSubcommand(args[0], args[1:])
	}

	flags := flag.NewFlagSet(os.Args[0], flag.ContinueOnError)
	flags.SetOutput(p.stderr)
	bell := flags.Bool("bell", false, "ring terminal bell on transitions into attention states")
	status := flags.Bool("status", false, "print a one-shot icons-only attention summary and exit")
	demo := flags.Bool("demo", false, "run the TUI with a curated synthetic snapshot (for screenshots); no mDNS, no shell-outs")
	debug := flags.Bool("debug", false, "show diagnostic UI elements (e.g. unreachable-instance footer)")
	logLevel := flags.String("log-level", "info", "log level: debug|info|warn|error")
	showVersion := flags.Bool("version", false, "print version and exit")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}

		return exitUsage
	}

	// A word after a flag is not a subcommand: only the first word routes.
	// Refuse it here, or it falls through to the TUI and evicts the running one.
	if flags.NArg() > 0 {
		return p.refuseUnknownCommand(flags.Arg(0))
	}

	if *showVersion {
		fmt.Fprintln(p.stdout, versionLine())
		return exitOK
	}

	cfg := config.Default()
	logger, closer, logPath, err := logging.Setup(*logLevel)
	if err != nil {
		fmt.Fprintln(p.stderr, err)
		return exitUsage
	}
	defer closer.Close()
	logger.Info("logging initialized", "path", logPath, "level", *logLevel)

	if *status {
		logger.Info("running status mode")
		if err := p.status(cfg, logger); err != nil {
			fmt.Fprintln(p.stderr, "mdns:", err)
			return exitFailed
		}
		return exitOK
	}

	if *demo {
		if err := p.demo(cfg, logger); err != nil {
			fmt.Fprintln(p.stderr, err)
			return exitFailed
		}
		return exitOK
	}

	// A TUI without a terminal cannot be used, and starting one evicts the
	// TUI that is running. An agent or script lands here, so point it at the
	// subcommands.
	if !p.interactive() {
		fmt.Fprintf(p.stderr, "cogitator: the TUI needs a terminal on stdin and stdout\n%s\n", p.subcommandList())
		return exitUsage
	}

	logger.Info("running tui mode", "bell", *bell, "debug", *debug)
	if err := p.tui(cfg, logger, version, *bell, *debug); err != nil {
		fmt.Fprintln(p.stderr, err)
		return exitFailed
	}

	return exitOK
}

// runSubcommand runs the subcommand called name. An unknown word is refused
// instead of falling through to the TUI, which would evict the running one.
func (p program) runSubcommand(name string, args []string) int {
	for _, sub := range slices.Concat(p.subcommands, p.hidden) {
		if sub.name == name {
			sub.run(args)
			return exitOK
		}
	}

	return p.refuseUnknownCommand(name)
}

func (p program) refuseUnknownCommand(word string) int {
	fmt.Fprintf(p.stderr, "unknown command %s\n%s\n", word, p.subcommandList())

	return exitUsage
}

func (p program) subcommandList() string {
	names := make([]string, len(p.subcommands))
	for i, sub := range p.subcommands {
		names[i] = sub.name
	}

	return "subcommands: " + strings.Join(names, ", ")
}

// runPickCommand shows the agent picker. A missing --client is resolved from
// the multiplexer, so the popup can omit it.
func runPickCommand(args []string) {
	flags := flag.NewFlagSet("pick", flag.ExitOnError)
	client := flags.String("client", "", "tmux client to jump (default: the invoking client; ignored under zellij)")
	flags.Parse(args)

	logger, closer := setupSubcommandLogger("pick")
	defer closer()

	if *client == "" {
		loc, _ := ui.NewBackend().CurrentLocation()
		*client = loc.Client
	}

	if err := ui.RunPick(config.Default(), logger, *client); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// runNextCommand jumps to the next agent needing attention. It always exits 0.
// Under tmux it prints nothing after flag parsing (run-shell would overlay any
// output); under zellij it prints its message in its own floating pane.
func runNextCommand(args []string) {
	flags := flag.NewFlagSet("next", flag.ExitOnError)
	client := flags.String("client", "", "tmux client to jump (default: the invoking client; ignored under zellij)")
	windowID := flags.String("window", "", "window (tmux) or tab (zellij) id the client is looking at (default: current)")
	sessionID := flags.String("session", "", "session id the client is looking at (default: current)")
	flags.Parse(args)

	logger, closer := setupSubcommandLogger("next")
	defer closer()

	backend := ui.NewBackend()
	if *client == "" || *windowID == "" || *sessionID == "" {
		loc, _ := backend.CurrentLocation()
		fillEmpty(client, loc.Client)
		fillEmpty(windowID, loc.WindowID)
		fillEmpty(sessionID, loc.SessionID)
	}

	if err := agentfeed.RunNext(context.Background(), backend, *client, *windowID, *sessionID, logger); err != nil {
		logger.Error("next failed", "err", err)
	}
}

// runTmuxCommand wires or removes the tmux key bindings. Unlike pick and next
// it runs from a terminal, so it reports to stdout/stderr and exits non-zero
// on failure.
func runTmuxCommand(args []string) {
	if len(args) == 0 || (args[0] != "install" && args[0] != "uninstall") {
		fmt.Fprintln(os.Stderr, "usage: cogitator tmux install|uninstall [flags]")
		os.Exit(2)
	}

	action := args[0]
	flags := flag.NewFlagSet("tmux "+action, flag.ExitOnError)
	opts := tmuxinstall.Options{}
	flags.StringVar(&opts.ConfigPath, "config", "", "tmux config file to edit (default: tmux's lookup order)")
	flags.BoolVar(&opts.DryRun, "dry-run", false, "print the changes without writing anything")
	flags.BoolVar(&opts.NoReload, "no-reload", false, "do not touch the running tmux server")
	if action == "install" {
		flags.StringVar(&opts.NextKey, "next-key", tmuxinstall.DefaultNextKey, "prefix key that jumps to the next agent needing attention")
		flags.StringVar(&opts.PickKey, "pick-key", tmuxinstall.DefaultPickKey, "prefix key that opens the agent picker")
		flags.StringVar(&opts.OverseerKey, "overseer-key", "", fmt.Sprintf("prefix key that jumps to the overseer (default: the key of the last install, else %q)", tmuxinstall.DefaultOverseerKey))
		flags.StringVar(&opts.Binary, "binary", "", "cogitator binary to bind (default: PATH lookup, then this executable)")
		flags.BoolVar(&opts.Force, "force", false, "install even when cogitator is already bound outside the owned file")
	}
	flags.Parse(args[1:])

	installer, err := newTmuxInstaller()
	if err == nil && action == "install" {
		err = installTmuxKeys(installer, opts)
	} else if err == nil {
		err = installer.Uninstall(opts)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// installTmuxKeys keeps the overseer key of the last install when the user
// passes no --overseer-key.
func installTmuxKeys(installer tmuxinstall.Installer, opts tmuxinstall.Options) error {
	fillEmpty(&opts.OverseerKey, installer.WithManagedKeys(tmuxinstall.Options{}).OverseerKey)

	return installer.Install(opts)
}

func newTmuxInstaller() (tmuxinstall.Installer, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return tmuxinstall.Installer{}, fmt.Errorf("resolve home directory: %w", err)
	}

	configPath, err := settings.ConfigPath()
	if err != nil {
		return tmuxinstall.Installer{}, err
	}

	return tmuxinstall.Installer{
		Home:          home,
		XDGConfigHome: os.Getenv("XDG_CONFIG_HOME"),
		OwnedPath:     filepath.Join(filepath.Dir(configPath), "tmux.conf"),
		LookPath:      exec.LookPath,
		Executable:    os.Executable,
		Tmux:          tmuxctl.DefaultRunner,
		Out:           os.Stdout,
		Warn:          os.Stderr,
	}, nil
}

// runZellijCommand adds or removes the next/pick keybinds and the sidebar in
// the user's zellij config. zellij hot-reloads config.kdl, so there is no
// reload step.
func runZellijCommand(args []string) {
	if len(args) == 0 || (args[0] != "install" && args[0] != "uninstall") {
		fmt.Fprintln(os.Stderr, "usage: cogitator zellij install|uninstall [flags]")
		os.Exit(2)
	}

	action := args[0]
	flags := flag.NewFlagSet("zellij "+action, flag.ExitOnError)
	opts := zellijinstall.Options{}
	noSidebar := false
	flags.StringVar(&opts.ConfigPath, "config", "", "zellij config file to edit (default: zellij's lookup order)")
	flags.BoolVar(&opts.DryRun, "dry-run", false, "print the changes without writing anything")
	if action == "install" {
		flags.StringVar(&opts.NextKey, "next-key", "", fmt.Sprintf("normal-mode key that jumps to the next agent needing attention (default %q)", zellijinstall.DefaultNextKey))
		flags.StringVar(&opts.PickKey, "pick-key", "", fmt.Sprintf("normal-mode key that opens the agent picker (default %q)", zellijinstall.DefaultPickKey))
		flags.StringVar(&opts.OverseerKey, "overseer-key", "", fmt.Sprintf("normal-mode key that jumps to the overseer (default: the key of the last install, else %q)", zellijinstall.DefaultOverseerKey))
		flags.StringVar(&opts.Binary, "binary", "", "cogitator binary to bind (default: PATH lookup, then this executable)")
		flags.StringVar(&opts.Plugin, "plugin", "", "cogitator zellij plugin wasm to dock as a sidebar in new sessions (default: the plugin bundled in this binary)")
		flags.BoolVar(&noSidebar, "no-sidebar", false, "bind next/pick only, without the sidebar plugin or default_layout")
		flags.StringVar(&opts.SidebarKey, "sidebar-key", "", fmt.Sprintf("normal-mode key that focuses the cogitator sidebar (default %q)", zellijinstall.DefaultSidebarKey))
		flags.BoolVar(&opts.Force, "force", false, "install even when the config already wires cogitator outside the owned block")
	}
	_ = flags.Parse(args[1:])

	if action == "install" {
		if err := withBundledPlugin(&opts, noSidebar); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}

	installer, err := newZellijInstaller()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	if action == "install" {
		err = installZellijKeys(installer, opts)
	} else {
		err = installer.Uninstall(opts)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// installZellijKeys keeps the overseer key of the last install when the user
// passes no --overseer-key.
func installZellijKeys(installer zellijinstall.Installer, opts zellijinstall.Options) error {
	managed, err := installer.WithManagedKeys(zellijinstall.Options{ConfigPath: opts.ConfigPath})
	if err != nil {
		return err
	}
	fillEmpty(&opts.OverseerKey, managed.OverseerKey)

	return installer.Install(opts)
}

func newZellijInstaller() (zellijinstall.Installer, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return zellijinstall.Installer{}, fmt.Errorf("resolve home directory: %w", err)
	}

	return zellijinstall.Installer{
		Home:       home,
		DataHome:   os.Getenv("XDG_DATA_HOME"),
		ConfigFile: os.Getenv("ZELLIJ_CONFIG_FILE"),
		ConfigDir:  os.Getenv("ZELLIJ_CONFIG_DIR"),
		LookPath:   exec.LookPath,
		Executable: os.Executable,
		Out:        os.Stdout,
	}, nil
}

// runSetupCommand wires everything cogitator supports on this machine,
// leaving wiring the user wrote by hand alone. Under tmux it reloads the
// running server; elsewhere it never touches one.
func runSetupCommand(args []string) {
	flags := flag.NewFlagSet("setup", flag.ExitOnError)
	binary := flags.String("binary", "", "cogitator binary every component runs (default: PATH lookup, then this executable)")
	yes := flags.Bool("yes", false, "accept the plan with the default keys, without prompting")
	dryRun := flags.Bool("dry-run", false, "print the plan without writing anything")
	check := flags.Bool("check", false, "print the plan and exit non-zero if anything is missing or stale; writes nothing")
	_ = flags.Parse(args)

	wizard, err := newSetupWizard(resolveHookBinary(*binary))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	if err := wizard.Run(setup.ModeFor(*yes, *dryRun, *check)); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func newSetupWizard(binary string) (setup.Wizard, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return setup.Wizard{}, fmt.Errorf("resolve home directory: %w", err)
	}

	tmuxInstaller, err := newTmuxInstaller()
	if err != nil {
		return setup.Wizard{}, err
	}

	zellijInstaller, err := newZellijInstaller()
	if err != nil {
		return setup.Wizard{}, err
	}

	var bundled *zellijinstall.BundledPlugin
	if wasm, ok := zellijplugin.Bundled(); ok {
		bundled = &zellijinstall.BundledPlugin{Wasm: wasm, Version: version}
	}

	cfg := config.Default()
	claudeHome, err := claudecode.HomeDir(cfg.ClaudeCodeHome)
	if err != nil {
		return setup.Wizard{}, err
	}

	env := setup.Env{LookPath: exec.LookPath, Output: commandOutput}

	return setup.Wizard{
		Binary: binary,
		Home:   home,
		Groups: []setup.Group{
			setup.TmuxGroup(env, tmuxInstaller, os.Getenv("TMUX") != ""),
			setup.ZellijGroup(env, zellijInstaller, bundled),
			setup.HooksGroup(env, hookinstall.Harnesses(cfg), os.Stdout),
			setup.SkillGroup(claudeHome, os.Stdout),
		},
		In:  os.Stdin,
		Out: os.Stdout,
	}, nil
}

func commandOutput(name string, args ...string) (string, error) {
	out, err := exec.Command(name, args...).Output()

	return string(out), err
}

func installOrForwardHook(args []string, install func([]string), send func(context.Context, io.Reader) error, stdin func() io.Reader) {
	if len(args) > 0 && args[0] == "install" {
		install(args[1:])
		return
	}

	// A closed cogitator TUI is the expected case, not a failure: exit 0
	// silently so the harness never shows a "hook failed" banner.
	if err := send(context.Background(), stdin()); err != nil && !errors.Is(err, hookipc.ErrListenerUnavailable) {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// runClaudeHookInstall merges cogitator's hooks into Claude Code's
// settings.json with the binary's absolute path in every command.
func runClaudeHookInstall(args []string) {
	flags := flag.NewFlagSet("claude-hook install", flag.ExitOnError)
	binary := flags.String("binary", "", "cogitator binary the hooks run (default: PATH lookup, then this executable)")
	force := flags.Bool("force", false, "install even when cogitator is already wired into Claude Code by hand")
	_ = flags.Parse(args)

	found, err := claudecode.InstallHooks(config.Default().ClaudeCodeHome, resolveHookBinary(*binary), *force)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	if found.State == installkit.Current {
		fmt.Printf("Claude Code hooks already set up: %s\n", found.Path)
		return
	}
	fmt.Printf("Installed Claude Code hooks: %s\n", found.Path)
	fmt.Println("Restart Claude Code for the hooks to take effect.")
}

// runCodexHookInstall merges cogitator's hooks into Codex's hooks.json.
// Codex skips untrusted hooks silently, so it ends with the trust step.
func runCodexHookInstall(args []string) {
	flags := flag.NewFlagSet("codex-hook install", flag.ExitOnError)
	binary := flags.String("binary", "", "cogitator binary the hooks run (default: PATH lookup, then this executable)")
	force := flags.Bool("force", false, "install even when cogitator is already wired into Codex by hand")
	_ = flags.Parse(args)

	bin := resolveHookBinary(*binary)
	found, err := codex.InstallHooks(config.Default().CodexHome, bin, *force)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	if found.State == installkit.Current {
		fmt.Printf("Codex hooks already set up: %s\n", found.Path)
		return
	}
	fmt.Printf("Installed Codex hooks: %s\n", found.Path)
	fmt.Printf("Start codex, run /hooks, and trust `%s`.\n", installkit.HookCommand(bin, codex.HookSubcommand))
}

// runHooksCommand wires every harness found on this machine to one binary.
func runHooksCommand(args []string) {
	if len(args) == 0 || args[0] != "install" {
		fmt.Fprintln(os.Stderr, "usage: cogitator hooks install [--binary PATH] [--force]")
		os.Exit(2)
	}

	flags := flag.NewFlagSet("hooks install", flag.ExitOnError)
	binary := flags.String("binary", "", "cogitator binary every hook runs (default: PATH lookup, then this executable)")
	force := flags.Bool("force", false, "install even where cogitator is already wired by hand")
	_ = flags.Parse(args[1:])

	harnesses := hookinstall.Harnesses(config.Default())
	if err := hookinstall.Install(harnesses, resolveHookBinary(*binary), *force, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// resolveHookBinary is the absolute cogitator binary hook commands run.
func resolveHookBinary(flagValue string) string {
	bin, err := installkit.ResolveBinary(flagValue, exec.LookPath, os.Executable)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	return bin
}

var errPluginNotBundled = errors.New("plugin not bundled in this build; build it with make plugin and pass --plugin")

// withBundledPlugin docks the plugin embedded in release builds unless the
// user passed --plugin or --no-sidebar.
func withBundledPlugin(opts *zellijinstall.Options, noSidebar bool) error {
	switch {
	case noSidebar && opts.Plugin != "":
		return errors.New("--plugin and --no-sidebar are mutually exclusive")
	case noSidebar || opts.Plugin != "":
		return nil
	}

	wasm, ok := zellijplugin.Bundled()
	if !ok {
		return errPluginNotBundled
	}
	opts.Bundled = &zellijinstall.BundledPlugin{Wasm: wasm, Version: version}

	return nil
}

// runOmpHookInstall writes the omp extension with this binary's absolute path
// baked in, so omp does not need cogitator on its PATH.
func runOmpHookInstall(args []string) {
	flags := flag.NewFlagSet("omp-hook install", flag.ExitOnError)
	force := flags.Bool("force", false, "install even when cogitator is already wired into omp by hand")
	_ = flags.Parse(args)

	exe, err := os.Executable()
	if err != nil {
		exe = ""
	}

	found, err := omp.InstallExtension("", exe, *force)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	if found.State == installkit.Current {
		fmt.Printf("omp live-attention extension already set up: %s\n", found.Path)
		return
	}
	fmt.Printf("Installed omp live-attention extension: %s\n", found.Path)
	fmt.Println("Restart any running omp sessions for it to take effect.")
}

// runAgentsCommand exposes the running TUI's agent feed to callers that cannot
// dial its socket, such as the zellij plugin.
func runAgentsCommand(args []string) {
	if len(args) == 0 || (args[0] != "list" && args[0] != "focus") {
		fmt.Fprintln(os.Stderr, "usage: cogitator agents list | focus --client <client> <agent-id>")
		os.Exit(2)
	}

	ctx := context.Background()
	feed := agentfeed.NewClient()

	if args[0] == "list" {
		exitOnAgentsError(printAgents(ctx, feed, os.Stdout))
		return
	}

	flags := flag.NewFlagSet("agents focus", flag.ExitOnError)
	client := flags.String("client", "", "client to jump (under zellij: the viewed session name)")
	_ = flags.Parse(args[1:])
	if flags.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: cogitator agents focus --client <client> <agent-id>")
		os.Exit(2)
	}

	exitOnAgentsError(feed.Focus(ctx, flags.Arg(0), *client))
}

// agentLister is the slice of agentfeed.Client that `agents list` uses.
type agentLister interface {
	List(ctx context.Context) ([]agents.Agent, error)
}

func printAgents(ctx context.Context, feed agentLister, stdout io.Writer) error {
	list, err := feed.List(ctx)
	if err != nil {
		return err
	}

	home, _ := os.UserHomeDir()
	out, err := agentfeed.ExportJSON(list, home)
	if err != nil {
		return err
	}

	_, err = stdout.Write(append(out, '\n'))

	return err
}

func exitOnAgentsError(err error) {
	if err == nil {
		return
	}

	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}

// agentFocuser is the slice of agentfeed.Client that `overseer` uses.
type agentFocuser interface {
	Focus(ctx context.Context, id, client string) error
}

// overseerCommand holds everything `cogitator overseer` reaches, so a test
// can run it without a TUI.
type overseerCommand struct {
	feed   agentFocuser
	folder func() (string, error)
	// currentClient names the multiplexer client that runs the command.
	currentClient func() string
	// snapshot prints the snapshot of the sessions.
	snapshot agentcli.CLI
	stderr   io.Writer
}

// overseerPrimeWord is the word after `overseer` that prints the snapshot
// instead of jumping to the session.
const overseerPrimeWord = "prime"

// runOverseerCommand jumps to the pinned overseer session. The running TUI
// starts the session when it is not up. `overseer prime` prints the snapshot
// that the session gets at its start.
func runOverseerCommand(args []string) {
	command := overseerCommand{
		feed:   agentfeed.NewClient(),
		folder: settings.OverseerDir,
		currentClient: func() string {
			loc, _ := ui.NewBackend().CurrentLocation()

			return loc.Client
		},
		snapshot: agentcli.New(os.Stdout, os.Stderr),
		stderr:   os.Stderr,
	}

	os.Exit(command.run(context.Background(), args))
}

// run returns the process exit code: exitUnavailable when no TUI runs.
func (c overseerCommand) run(ctx context.Context, args []string) int {
	// The session start hook runs `overseer prime`. It takes no argument, and
	// a word after it must not turn the hook into a failure.
	if len(args) > 0 && args[0] == overseerPrimeWord {
		// The hook runs in the pane of the overseer, so its client is the one
		// that `cogitator jump --client` must move.
		c.snapshot.CurrentClient = c.currentClient

		return c.snapshot.Prime(ctx)
	}

	flags := flag.NewFlagSet("overseer", flag.ContinueOnError)
	flags.SetOutput(c.stderr)
	client := flags.String("client", "", "tmux client to jump (default: the invoking client; ignored under zellij)")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}

		return exitUsage
	}
	if flags.NArg() > 0 {
		fmt.Fprintln(c.stderr, "usage: cogitator overseer [--client <client>] | cogitator overseer prime")
		return exitUsage
	}

	folder, err := c.folder()
	if err != nil {
		fmt.Fprintln(c.stderr, err)
		return exitFailed
	}

	if *client == "" {
		*client = c.currentClient()
	}

	err = c.feed.Focus(ctx, agents.OverseerID(folder), *client)
	if errors.Is(err, agentfeed.ErrNotRunning) {
		fmt.Fprintln(c.stderr, "cogitator overseer:", err)
		return exitUnavailable
	}
	if err != nil {
		fmt.Fprintln(c.stderr, err)
		return exitFailed
	}

	return exitOK
}

// runSessionsCommand answers from the session records with one JSON document.
// Its exit code is the class of the outcome.
func runSessionsCommand(args []string) {
	os.Exit(agentcli.New(os.Stdout, os.Stderr).Sessions(context.Background(), args))
}

// runStandupCommand answers what each agent does now with one JSON document.
// Its exit code is the class of the outcome.
func runStandupCommand(args []string) {
	os.Exit(agentcli.New(os.Stdout, os.Stderr).Standup(context.Background(), args))
}

// runJumpCommand moves a multiplexer client to one session and answers with
// one JSON document. Its exit code is the class of the outcome.
func runJumpCommand(args []string) {
	os.Exit(agentcli.New(os.Stdout, os.Stderr).Jump(context.Background(), args))
}

// runDispatchCommand starts a new session through the running TUI and
// answers with one JSON document. Its exit code is the class of the outcome.
func runDispatchCommand(args []string) {
	os.Exit(agentcli.New(os.Stdout, os.Stderr).Dispatch(context.Background(), os.Stdin, args))
}

// runWorkspacesCommand creates a workspace through the running TUI and
// answers with one JSON document. Its exit code is the class of the outcome.
func runWorkspacesCommand(args []string) {
	os.Exit(agentcli.New(os.Stdout, os.Stderr).Workspaces(context.Background(), args))
}

// runGuideCommand prints the guide for an agent, as markdown, from this
// binary.
func runGuideCommand(args []string) {
	os.Exit(agentcli.New(os.Stdout, os.Stderr).Guide(args))
}

// setupSubcommandLogger logs to the cogitator log file; a failure to open it
// must not surface in a popup or run-shell overlay, so it falls back to the
// default logger.
func setupSubcommandLogger(name string) (*slog.Logger, func()) {
	logger, closer, _, err := logging.Setup("info")
	if err != nil {
		return slog.Default(), func() {}
	}

	logger.Info("running subcommand", "name", name)

	return logger, func() { closer.Close() }
}

func fillEmpty(dst *string, value string) {
	if *dst == "" {
		*dst = value
	}
}

func versionLine() string {
	v := version
	c := commit
	d := date
	modulePath := "cogitator"

	if bi, ok := debug.ReadBuildInfo(); ok {
		if bi.Main.Path != "" {
			modulePath = bi.Main.Path
		}
		if (v == "" || v == "dev") && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
			v = bi.Main.Version
		}
		for _, s := range bi.Settings {
			switch s.Key {
			case "vcs.revision":
				if c == "" {
					c = s.Value
				}
			case "vcs.time":
				if d == "" {
					d = s.Value
				}
			case "vcs.modified":
				if s.Value == "true" && c != "" {
					c += "-dirty"
				}
			}
		}
	}

	if v == "" {
		v = "dev"
	}
	if c == "" {
		c = "unknown"
	}
	if d == "" {
		d = "unknown"
	}
	return fmt.Sprintf("%s version=%s commit=%s date=%s", modulePath, v, c, d)
}
