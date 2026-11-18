package main

import (
	"fmt"
	"os"
	"path/filepath"
)

func cmdRemove(pluginID string) {
	discovered := discoverPlugins()

	var dp *DiscoveredPlugin
	for i := range discovered {
		if discovered[i].Manifest.ID == pluginID {
			dp = &discovered[i]
			break
		}
	}
	if dp == nil {
		fmt.Fprintf(os.Stderr, "Plugin '%s' not found.\n", pluginID)
		os.Exit(1)
	}

	switch dp.Source {
	case SourceBundled:
		fmt.Fprintf(os.Stderr, "Plugin '%s' is bundled with BranchKit and cannot be removed.\n", pluginID)
		os.Exit(1)
	case SourceDev:
		fmt.Fprintf(os.Stderr, "Plugin '%s' is in the local dev directory. Remove it manually from %s.\n", pluginID, dp.ManifestDir)
		os.Exit(1)
	}

	uninstalled, err := removeUserPlugin(dp)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Failed to remove plugin: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("Removed plugin '%s'.\n", pluginID)
	if uninstalled {
		fmt.Println("BranchKit stopped it and cleared what it was allowed.")
		return
	}
	fmt.Fprintf(os.Stderr, "BranchKit could not be asked to uninstall it, so its record of what '%s' was allowed is still there:\n"+
		"a plugin installed later under this id starts with those permissions, and keeps them until it is\n"+
		"uninstalled from Settings → Plugins, which clears the record.\n", pluginID)
	notifyPlatform()
}

// removeUserPlugin removes a user-installed plugin and reports whether the
// running app uninstalled it.
//
// The app is asked first, while the plugin is still there to uninstall.
// Only the app can revoke what the plugin was allowed (its privileges, and
// every grant keyed by its id), and deleting the folder alone leaves all of
// it behind: a different plugin installed later under the same id would
// start with those permissions and never ask. The files are removed here
// either way, so a removal the app could not take part in still removes
// the plugin; the caller then says what was left.
func removeUserPlugin(dp *DiscoveredPlugin) (uninstalled bool, err error) {
	id := dp.Manifest.ID
	uninstalled = uninstallThroughApp(id)
	if err := os.RemoveAll(dp.ManifestDir); err != nil {
		return uninstalled, err
	}
	removeBlobs(id)
	removeSourceMeta(id)
	return uninstalled, nil
}

// uninstallThroughApp asks a running app to uninstall a plugin: stop it,
// revoke every consent record it holds, drop its commands and reload. False
// when no app is running, or when the app refuses this caller (the route
// takes the host token, which only a development build writes).
func uninstallThroughApp(pluginID string) bool {
	if err := resolveDevBaseURL(); err != nil {
		return false
	}
	token := readHostToken()
	if token == "" {
		return false
	}
	_, status, err := devHTTP("POST", "/settings/plugins/uninstall", token,
		map[string]any{"plugin_id": pluginID})
	return err == nil && status >= 200 && status < 300
}

// removeBlobs clears the blobs a removed plugin provided and the platform's
// record of them. `lifetime: persistent` promises the bytes last until
// uninstall, and nothing did the uninstall half: they outlived the plugin.
// os.RemoveAll removes a symlink rather than following it, so a link the
// provider planted in its own blob directory cannot redirect this.
func removeBlobs(pluginID string) {
	root := appSupportDir()
	for _, p := range []string{
		filepath.Join(root, "blobs", pluginID),
		filepath.Join(root, "blob-state", pluginID+".json"),
	} {
		if err := os.RemoveAll(p); err != nil {
			fmt.Fprintf(os.Stderr, "warning: could not remove %s: %v\n", p, err)
		}
	}
}
