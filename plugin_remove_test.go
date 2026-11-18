package main

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

// installedForRemoval puts a user-installed plugin in the scratch
// app-support folder and returns it as discovery reports it.
func installedForRemoval(t *testing.T, id string) *DiscoveredPlugin {
	t.Helper()
	dir := filepath.Join(userPluginsDir(), id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(`{"id":"`+id+`","name":"Weather","version":"1.0.0"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, p := range discoverPlugins() {
		if p.Manifest.ID == id {
			if p.Source != SourceUser {
				t.Fatalf("%s discovered as %s", id, p.Source)
			}
			return &p
		}
	}
	t.Fatalf("%s was not discovered", id)
	return nil
}

// Removing a plugin goes through the running app's uninstall, which is the
// only thing that revokes what the plugin was allowed. Deleting the folder
// alone left every grant keyed by the id, for the next plugin installed
// under it.
func TestRemoveUninstallsThroughTheRunningApp(t *testing.T) {
	seen := fakeApp(t, func(req judgeRequest) (int, any) {
		// Asked while the plugin is still installed: the app's uninstall
		// reads what it is removing.
		if _, err := os.Stat(filepath.Join(userPluginsDir(), "weather", "plugin.json")); err != nil {
			t.Errorf("the app was asked after the folder was deleted: %v", err)
		}
		return http.StatusNoContent, ""
	})
	if err := os.WriteFile(filepath.Join(appSupportDir(), "host.token"), []byte("tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dp := installedForRemoval(t, "weather")

	uninstalled, err := removeUserPlugin(dp)
	if err != nil || !uninstalled {
		t.Fatalf("uninstalled=%v err=%v, want the app's uninstall", uninstalled, err)
	}
	if len(*seen) != 1 {
		t.Fatalf("requests = %+v, want one", *seen)
	}
	got := (*seen)[0]
	if got.method != http.MethodPost || got.path != "/settings/plugins/uninstall" || got.auth != "Bearer tok" {
		t.Errorf("request = %s %s auth %q", got.method, got.path, got.auth)
	}
	if _, err := os.Stat(dp.ManifestDir); !os.IsNotExist(err) {
		t.Errorf("the plugin's folder is still there: %v", err)
	}
}

// With no app to ask, or one that refuses the caller, the files still go
// and the caller is told the app took no part, so it can say what is left.
func TestRemoveWithoutTheAppStillRemovesAndSaysSo(t *testing.T) {
	t.Run("no app", func(t *testing.T) {
		t.Setenv("BRANCHKIT_APP_SUPPORT", t.TempDir())
		dp := installedForRemoval(t, "weather")
		uninstalled, err := removeUserPlugin(dp)
		if err != nil || uninstalled {
			t.Fatalf("uninstalled=%v err=%v with no app running", uninstalled, err)
		}
		if _, err := os.Stat(dp.ManifestDir); !os.IsNotExist(err) {
			t.Errorf("the plugin's folder is still there: %v", err)
		}
	})
	t.Run("the app refuses", func(t *testing.T) {
		fakeApp(t, func(judgeRequest) (int, any) { return http.StatusUnauthorized, "" })
		if err := os.WriteFile(filepath.Join(appSupportDir(), "host.token"), []byte("stale"), 0o600); err != nil {
			t.Fatal(err)
		}
		dp := installedForRemoval(t, "weather")
		uninstalled, err := removeUserPlugin(dp)
		if err != nil || uninstalled {
			t.Fatalf("uninstalled=%v err=%v though the app answered 401", uninstalled, err)
		}
		if _, err := os.Stat(dp.ManifestDir); !os.IsNotExist(err) {
			t.Errorf("the plugin's folder is still there: %v", err)
		}
	})
	t.Run("no token", func(t *testing.T) {
		seen := fakeApp(t, func(judgeRequest) (int, any) { return http.StatusNoContent, "" })
		dp := installedForRemoval(t, "weather")
		if uninstalled, _ := removeUserPlugin(dp); uninstalled {
			t.Fatal("no token, yet the app is said to have uninstalled it")
		}
		for _, r := range *seen {
			if r.path == "/settings/plugins/uninstall" {
				t.Fatalf("a tokenless uninstall was sent: %+v", r)
			}
		}
	})
}
