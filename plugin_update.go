package main

import (
	"fmt"
	"os"
	"strings"
)

// parseUpdateArgs reads what follows `plugin update`: at most one plugin id,
// and --yes / -y to accept an update that expands what a plugin can do
// without the interactive question. A flag is never taken for the id, and an
// unknown one is refused rather than dropped: the consent refusal tells a
// script to pass --yes, so this subcommand has to take it.
func parseUpdateArgs(args []string) (pluginID string, yes bool, err error) {
	for _, arg := range args {
		switch {
		case arg == "--yes" || arg == "-y":
			yes = true
		case strings.HasPrefix(arg, "-"):
			return "", false, fmt.Errorf("unknown flag %q", arg)
		case pluginID != "":
			return "", false, fmt.Errorf("one plugin id at a time (got %q and %q)", pluginID, arg)
		default:
			pluginID = arg
		}
	}
	return pluginID, yes, nil
}

// cmdUpdate updates a single plugin or all plugins with available updates.
// If pluginID is empty, updates all user-installed plugins that have newer releases.
func cmdUpdate(pluginID string) {
	if pluginID == "" {
		cmdUpdateAll()
		return
	}

	plugins := discoverPlugins()
	var found *DiscoveredPlugin
	for i := range plugins {
		if plugins[i].Manifest.ID == pluginID {
			found = &plugins[i]
			break
		}
	}
	if found == nil {
		fmt.Fprintf(os.Stderr, "Error: plugin '%s' not found\n", pluginID)
		os.Exit(1)
	}
	if found.Source != SourceUser {
		fmt.Fprintf(os.Stderr, "Error: plugin '%s' is %s — only user-installed plugins can be updated\n", pluginID, found.Source)
		os.Exit(1)
	}

	meta, ok := readSourceMeta(found.Manifest.ID)
	if !ok {
		fmt.Fprintf(os.Stderr, "Error: plugin '%s' has no install source metadata — cannot determine update source\n", pluginID)
		os.Exit(1)
	}

	if strings.HasPrefix(meta.Source, localSourcePrefix) {
		fmt.Fprintf(os.Stderr, "Error: plugin '%s' was installed from a local folder (%s) — install it from that folder again to update it\n", pluginID, strings.TrimPrefix(meta.Source, localSourcePrefix))
		os.Exit(1)
	}

	fmt.Printf("Updating %s from %s...\n", pluginID, meta.Source)
	if err := installFromGitHub(meta.Source, nil, pluginID); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}

func cmdUpdateAll() {
	updates := checkUpdatesForPlugins()

	if len(updates) == 0 {
		fmt.Println("All plugins are up to date.")
		return
	}

	fmt.Printf("Updating %d plugin(s)...\n\n", len(updates))
	var failed int
	for _, u := range updates {
		fmt.Printf("--- %s (%s → %s) ---\n", u.ID, u.Current, u.Latest)
		if err := installFromGitHub(u.Source, nil, u.ID); err != nil {
			fmt.Fprintf(os.Stderr, "Error updating %s: %v\n", u.ID, err)
			failed++
			continue
		}
		fmt.Println()
	}

	if failed > 0 {
		fmt.Fprintf(os.Stderr, "\n%d plugin(s) failed to update.\n", failed)
		os.Exit(1)
	}
	fmt.Printf("Updated %d plugin(s) successfully.\n", len(updates))
}
