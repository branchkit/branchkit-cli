package main

import (
	"fmt"
	"os"
	"strings"
)

func main() {
	os.Args = stripGlobalFlags(os.Args)
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(0)
	}

	// A help flag ANYWHERE wins, before any command runs. Most subcommands
	// parse flags with a switch that ignores what it does not know, so
	// `dev init --help` used to scaffold `my-plugin/` with every default and
	// build it, and `plugin install --help` went looking for a plugin named
	// "--help".
	if usage := usageFor(os.Args[1:]); usage != nil {
		usage()
		return
	}

	switch os.Args[1] {
	case "plugin":
		if len(os.Args) < 3 {
			printPluginUsage()
			os.Exit(1)
		}
		switch os.Args[2] {
		case "list":
			cmdList()
		case "info":
			if len(os.Args) < 4 {
				fmt.Fprintln(os.Stderr, "Usage: branchkit-cli plugin info <plugin-id>")
				os.Exit(1)
			}
			cmdInfo(os.Args[3])
		case "remove":
			if len(os.Args) < 4 {
				fmt.Fprintln(os.Stderr, "Usage: branchkit-cli plugin remove <plugin-id>")
				os.Exit(1)
			}
			cmdRemove(os.Args[3])
		case "install":
			if len(os.Args) < 4 {
				fmt.Fprintln(os.Stderr, "Usage: branchkit-cli plugin install <source> [--build] [--force] [--preview] [--yes] [--expect-consent=<digest>]")
				os.Exit(1)
			}
			source := os.Args[3]
			var build, force, preview bool
			for _, arg := range os.Args[4:] {
				switch arg {
				case "--build":
					build = true
				case "--force":
					force = true
				case "--preview":
					preview = true
				case "--yes", "-y":
					installAssumeYes = true
				default:
					if d, ok := strings.CutPrefix(arg, "--expect-consent="); ok {
						installExpectConsent = d
					}
				}
			}
			if preview {
				cmdPreview(source)
			} else {
				cmdInstall(source, build, force)
			}
		case "package":
			cmdPluginPackage(os.Args[3:])
		case "check-updates":
			cmdCheckUpdates()
		case "check-blocklist":
			cmdCheckBlocklist()
		case "update":
			pluginID, yes, err := parseUpdateArgs(os.Args[3:])
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\nUsage: branchkit-cli plugin update [plugin-id] [--yes]\n", err)
				os.Exit(1)
			}
			if yes {
				installAssumeYes = true
			}
			cmdUpdate(pluginID)
		default:
			fmt.Fprintf(os.Stderr, "Unknown plugin command: %s\n", os.Args[2])
			printPluginUsage()
			os.Exit(1)
		}
	case "artifact", "model": // "model" is a deprecated alias, removed one release after the models->artifacts rename
		if len(os.Args) < 3 {
			printArtifactUsage()
			os.Exit(1)
		}
		switch os.Args[2] {
		case "download":
			if len(os.Args) < 4 {
				fmt.Fprintln(os.Stderr, "Usage: branchkit-cli artifact download <plugin/artifact-name>")
				os.Exit(1)
			}
			cmdModelDownload(os.Args[3])
		case "list":
			cmdModelList()
		default:
			fmt.Fprintf(os.Stderr, "Unknown artifact command: %s\n", os.Args[2])
			printArtifactUsage()
			os.Exit(1)
		}
	case "runtime":
		if len(os.Args) < 3 {
			printRuntimeUsage()
			os.Exit(1)
		}
		switch os.Args[2] {
		case "install":
			if len(os.Args) < 4 {
				fmt.Fprintln(os.Stderr, "Usage: branchkit-cli runtime install <name>")
				os.Exit(1)
			}
			cmdRuntimeInstall(os.Args[3])
		case "list":
			cmdRuntimeList()
		default:
			fmt.Fprintf(os.Stderr, "Unknown runtime command: %s\n", os.Args[2])
			printRuntimeUsage()
			os.Exit(1)
		}
	case "dev":
		if len(os.Args) < 3 {
			printDevUsage()
			os.Exit(1)
		}
		switch os.Args[2] {
		case "init":
			cmdDevInit(os.Args[3:])
		case "build":
			cmdDevBuild(os.Args[3:])
		case "test":
			cmdDevTest(os.Args[3:])
		case "check-settings":
			cmdDevCheckSettings(os.Args[3:])
		case "agents":
			cmdDevAgents(os.Args[3:])
		case "watch":
			cmdDevWatch(os.Args[3:])
		case "logs":
			cmdDevLogs(os.Args[3:])
		case "plog":
			cmdDevPlog(os.Args[3:])
		case "diagnose":
			cmdDevDiagnose(os.Args[3:])
		case "events":
			cmdDevEvents(os.Args[3:])
		case "smoke":
			cmdDevSmoke(os.Args[3:])
		case "say":
			cmdDevSay(os.Args[3:])
		case "chain":
			cmdDevChain(os.Args[3:])
		case "vocab":
			cmdDevVocab(os.Args[3:])
		case "margins":
			cmdDevMargins(os.Args[3:])
		case "bisect":
			cmdDevBisect(os.Args[3:])
		case "trial":
			cmdDevTrial(os.Args[3:])
		case "platforms":
			cmdDevPlatforms(os.Args[3:])
		case "help", "--help", "-h":
			printDevUsage()
		default:
			fmt.Fprintf(os.Stderr, "Unknown dev command: %s\n", os.Args[2])
			printDevUsage()
			os.Exit(1)
		}
	case "docs":
		cmdDocs(os.Args[2:])
	case "app":
		cmdApp(os.Args[2:])
	case "registry":
		if len(os.Args) < 3 {
			printRegistryUsage()
			os.Exit(1)
		}
		switch os.Args[2] {
		case "keygen":
			cmdRegistryKeygen(os.Args[3:])
		case "sign":
			cmdRegistrySign(os.Args[3:])
		case "power-line":
			cmdRegistryPowerLine(os.Args[3:])
		case "check":
			cmdRegistryCheck(os.Args[3:])
		default:
			fmt.Fprintf(os.Stderr, "Unknown registry command: %s\n", os.Args[2])
			printRegistryUsage()
			os.Exit(1)
		}
	case "mcp":
		cmdMCP(os.Args[2:])
	case "report":
		cmdReport(os.Args[2:])
	case "version", "--version":
		cmdVersion()
	case "help", "--help", "-h":
		printUsage()
	default:
		fmt.Fprintf(os.Stderr, "Unknown command: %s\n", os.Args[1])
		printUsage()
		os.Exit(1)
	}
}

// specificUsage is the help for a subcommand that has its own; anything not
// here answers with its group's usage.
var specificUsage = map[string]func(){
	"dev events":    printDevEventsUsage,
	"dev bisect":    printDevBisectUsage,
	"dev vocab":     printDevVocabUsage,
	"dev margins":   printDevMarginsUsage,
	"dev trial":     printDevTrialUsage,
	"dev platforms": printDevPlatformsUsage,
}

var groupUsage = map[string]func(){
	"plugin":   printPluginUsage,
	"app":      printAppUsage,
	"artifact": printArtifactUsage,
	"model":    printArtifactUsage, // deprecated alias
	"runtime":  printRuntimeUsage,
	"dev":      printDevUsage,
	"mcp":      printMCPUsage,
	"docs":     printDocsUsage,
	"registry": printRegistryUsage,
	"report":   printReportUsage,
}

// usageFor returns the usage printer to run when args (everything after the
// program name) ask for help, and nil when they do not. Only the exact tokens
// `--help` and `-h` count, so a quoted phrase handed to `dev say` is safe
// unless it IS one of those.
// stripGlobalFlags removes flags that apply to every command, wherever they
// appear before a `--` separator (everything after `--` passes through
// untouched), and records them. Today that is only --dev, which points the
// CLI at a development build's app-support folder (see appSupportDir).
func stripGlobalFlags(args []string) []string {
	out := make([]string, 0, len(args))
	passthrough := false
	for i, a := range args {
		if i > 0 && !passthrough {
			if a == "--" {
				passthrough = true
			} else if a == "--dev" {
				devFolder = true
				continue
			}
		}
		out = append(out, a)
	}
	return out
}

func usageFor(args []string) func() {
	asked := false
	for _, a := range args {
		if a == "--help" || a == "-h" {
			asked = true
			break
		}
	}
	if !asked || len(args) == 0 {
		return nil
	}
	if len(args) >= 2 {
		if u, ok := specificUsage[args[0]+" "+args[1]]; ok {
			return u
		}
	}
	if u, ok := groupUsage[args[0]]; ok {
		return u
	}
	return printUsage
}

func printUsage() {
	fmt.Println("branchkit-cli — BranchKit plugin manager")
	fmt.Println()
	fmt.Println("Usage: branchkit-cli [--dev] <command>")
	fmt.Println()
	fmt.Println("Global flags:")
	fmt.Println("  --dev                              Target a development build's data folder instead of the")
	fmt.Println("                                     installed app's (also: BRANCHKIT_DEV=1). Ignored when the")
	fmt.Println("                                     app runs the CLI: it passes its folder in BRANCHKIT_APP_SUPPORT.")
	fmt.Println()
	fmt.Println("Commands:")
	fmt.Println("  plugin install <source> [--build] [--force]  Install a plugin")
	fmt.Println("  plugin list                        List installed plugins")
	fmt.Println("  plugin remove <plugin-id>          Remove a user-installed plugin")
	fmt.Println("  plugin info <plugin-id>            Show plugin details")
	fmt.Println("  plugin check-updates               Check for available updates (JSON)")
	fmt.Println("  plugin update [plugin-id] [--yes]  Update one or all plugins")
	fmt.Println("  app check-updates [--current V]    Check for a newer BranchKit release (JSON)")
	fmt.Println("  app download [flags]               Download and verify a BranchKit release for this machine")
	fmt.Println("  artifact download <plugin/name>    Download a model or other artifact a plugin declares")
	fmt.Println("  artifact list                      List installed artifacts and what plugins declare")
	fmt.Println("  mcp --connection <id>              Serve BranchKit reads to an AI app over MCP (stdio)")
	fmt.Println("  runtime install <name>             Install a managed language runtime (python)")
	fmt.Println("  runtime list                       List installed managed runtimes")
	fmt.Println("  docs path                          Print the platform docs directory (markdown — grep it)")
	fmt.Println("  docs sync                          Copy bundled docs to a stable path")
	fmt.Println("  report [flags]                     Save a problem report (recent logs, cleaned) to send")
	fmt.Println("  version                            Print this CLI's version")
	fmt.Println()
	fmt.Println("  dev init [flags]                   Scaffold a new plugin from template")
	fmt.Println("  dev build [path]                   Build a plugin from source")
	fmt.Println("  dev test [path] [flags]            Build, check and conformance-test a plugin")
	fmt.Println("  dev agents [path] [--force]        Write AGENTS.md (instructions for AI coding agents)")
	fmt.Println("  dev watch [path]                   Watch + rebuild + reload on changes")
	fmt.Println()
	fmt.Println("  Diagnose a plugin against the running app:")
	fmt.Println("  dev smoke [--json]                 Side-effect-free health sweep — executes nothing")
	fmt.Println("  dev logs [plugin-id] [flags]       Tail the app log")
	fmt.Println("  dev plog <plugin-id> [flags]       Query a plugin's debug log (--since/--tag/--exclude)")
	fmt.Println("  dev events [--plugin ID] [flags]   Query matching events (--types/--since/--severity/--source audit)")
	fmt.Println("  dev chain [tr_id] [--json]         Follow one command's correlated event chain")
	fmt.Println("  dev say <text> [--simulate]        Inject a transcript; --simulate sinks dispatch, reports what would run")
	fmt.Println("  dev vocab <word>...                Why is (or isn't) this word hearable — committed/staged/dropped")
	fmt.Println("  dev margins --collection NAME      Recognition-margin distribution of a keyed log")
	fmt.Println()
	fmt.Println("  help                               Show this help")
}

func printRuntimeUsage() {
	fmt.Println("Usage: branchkit-cli runtime <command>")
	fmt.Println()
	fmt.Println("Commands:")
	fmt.Println("  install <name>  Install a managed language runtime (available: python)")
	fmt.Println("  list            List installed managed runtimes")
}

func printArtifactUsage() {
	fmt.Println("Usage: branchkit-cli artifact <command>")
	fmt.Println()
	fmt.Println("Commands:")
	fmt.Println("  download <plugin/name>  Provision a model or other artifact a plugin declares")
	fmt.Println("  list                    List installed artifacts and what plugins declare")
	fmt.Println()
	fmt.Println("`model` is an older name for this command and still works.")
	printDeclaredModels(os.Stdout)
}

func printDevUsage() {
	fmt.Println("Usage: branchkit-cli dev <command>")
	fmt.Println()
	fmt.Println("Commands:")
	fmt.Println("  init [--name NAME] [--template go|ts|py] [--description DESC]")
	fmt.Println("        Scaffold a new plugin from template")
	fmt.Println("  build [path] [--os darwin|linux|windows] [--arch amd64|arm64]   cross-builds land in dist/<os>-<arch>/")
	fmt.Println("        Build with the manifest's dev.build recipe; with none, or when")
	fmt.Println("        cross-building, detect the build system from the source layout")
	fmt.Println("  test [path] [--static-only] [--no-build] [--json]")
	fmt.Println("        Build the plugin, then check its manifest and source and run it")
	fmt.Println("        under the test harness. A failure or warning names its docs page")
	fmt.Println("        (under `branchkit-cli docs path`)")
	fmt.Println("  check-settings [path] [--no-build] [--json]")
	fmt.Println("        Build the plugin, render each settings tab as the app does and")
	fmt.Println("        fail on a control that cannot work: a handler that does nothing,")
	fmt.Println("        a call to a method the plugin never registered, a dialog the")
	fmt.Println("        settings frame blocks, a signal name the browser lowercases.")
	fmt.Println("        Fake data in conformance/plugin-data/ is copied into the plugin's")
	fmt.Println("        data folder first, so controls that only show with data are checked")
	fmt.Println("  agents [path] [--force]")
	fmt.Println("        Write AGENTS.md, instructions for an AI coding agent working on the")
	fmt.Println("        plugin, and a CLAUDE.md that imports it. `dev init` writes both; this")
	fmt.Println("        adds them to a plugin made before it did")
	fmt.Println("  platforms [path...] [--json]")
	fmt.Println("        Which platforms will this plugin work on? Derives the operations")
	fmt.Println("        your code actually calls and says where each one answers —")
	fmt.Println("        at build time, while you are here to act on it")
	fmt.Println("  watch [path]")
	fmt.Println("        Watch for changes, rebuild, and have the app restart the plugin")
	fmt.Println("  logs [plugin-id] [--source TAG] [--json]")
	fmt.Println("        Tail the app log (branchkit.log; --json streams show-all.current.jsonl),")
	fmt.Println("        optionally filtered")
	fmt.Println("  plog <plugin-id> [--since 30s] [--tag GLOB[,GLOB]] [--exclude GLOB[,GLOB]] [--level warn] [--limit N] [--json]")
	fmt.Println("        One-shot query of plugin-logs/<id>.log — server does the time math")
	fmt.Println("  diagnose <plugin-id> [--since 1h] [--json]")
	fmt.Println("        One snapshot of a plugin in the running app: status, recent warnings")
	fmt.Println("        and errors, log tail, what it last received, the last chains that")
	fmt.Println("        touched it, and the commands to dig further. Works on Developer Access")
	fmt.Println("  smoke [--json]")
	fmt.Println("        Side-effect-free health sweep of the running app (preview resolves,")
	fmt.Println("        vocab lag, transcript transport) — executes nothing. Reads app-wide")
	fmt.Println("        state, so it needs a development build, not Developer Access")
	fmt.Println("  say <text> [--pipeline NAME] [--simulate]")
	fmt.Println("        Inject a synthetic transcript — matched commands REALLY execute")
	fmt.Println("        unless --simulate, which sinks every action dispatch on the chain")
	fmt.Println("        and reports what would have run. Mode tags it sets are put back")
	fmt.Println("        afterwards, except by a pipeline its plugin runs itself; bus events")
	fmt.Println("        still emit")
	fmt.Println("  chain [tr_id] [--limit N] [--json]")
	fmt.Println("        Query correlated event chains (no id = recent-chains index; under")
	fmt.Println("        Developer Access, your plugin's recent records instead)")
	fmt.Println("  events [--tr id] [--types GLOB[,GLOB]] [--plugin ID] [--severity warn] [--since 1h] [--source show-all|audit] [--limit N] [--json]")
	fmt.Println("        Query matching event records across the streams (--tr = one causal chain).")
	fmt.Println("        --source audit --types 'consent.**' is the pre-submission self-check:")
	fmt.Println("        what your plugin attempted, what was refused, what the user decided")
	fmt.Println("  vocab <word> [word...] [--json]")
	fmt.Println("        Grammar-membership verdict per word: hearable now / staged /")
	fmt.Println("        dropped (record exists, word absent from the union) / unknown —")
	fmt.Println("        with your own contributing commands and entity collections named")
	fmt.Println("  margins --collection NAME")
	fmt.Println("        Recognition-margin distribution (verdict-split) of a keyed")
	fmt.Println("        recognition log, read via its compacted projection — for floor siting")
	fmt.Println("  bisect [--pin ID]... | bisect restore | bisect cancel")
	fmt.Println("  trial --template go|ts|py [--listener | --network] [--keep]   scaffold a plugin and run it through the real app")
	fmt.Println("        Find WHICH plugin causes a symptom by disabling dependency-closed")
	fmt.Println("        halves and asking you after each round — you are the oracle")
}

func printPluginUsage() {
	fmt.Println("Usage: branchkit-cli plugin <command>")
	fmt.Println()
	fmt.Println("Commands:")
	fmt.Println("  install <source> [--build] [--force]  Install from GitHub (github:owner/repo) or local path")
	fmt.Println("  list                        List installed plugins")
	fmt.Println("  remove <plugin-id>          Remove a user-installed plugin")
	fmt.Println("  info <plugin-id>            Show plugin details")
	fmt.Println("  package [dir] [--binary P] [--os O] [--arch A] [--name N] [--out D]")
	fmt.Println("        Build the release tarball + checksum (language/CI-agnostic; sign & upload next)")
	fmt.Println("  check-updates               Check for available updates (JSON output)")
	fmt.Println("  update [plugin-id]          Update one or all plugins")
}
