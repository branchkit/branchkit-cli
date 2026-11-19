//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// A plugin can write its own folder, and this tool runs outside its sandbox
// with output the plugin can read: a `plugin_file` part must never follow a
// link out of the folder.
func TestPluginFileRefusesLinksOutOfTheFolder(t *testing.T) {
	home := isolateHome(t)
	pluginDir := filepath.Join(home, "plugin")
	outside := filepath.Join(home, "outside")
	for _, d := range []string{filepath.Join(pluginDir, "real"), outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	secret := filepath.Join(outside, "secret.txt")
	for _, f := range []string{secret, filepath.Join(pluginDir, "real", "own.bin")} {
		if err := os.WriteFile(f, []byte("data"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// A symlink as the file, a symlinked folder on the way, a hard link, a
	// FIFO (which must not block the open), and a link that stays inside.
	if err := os.Symlink(secret, filepath.Join(pluginDir, "leaf")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(pluginDir, "dir")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(secret, filepath.Join(pluginDir, "hard")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(pluginDir, "fifo"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(pluginDir, "real"), filepath.Join(pluginDir, "inner")); err != nil {
		t.Fatal(err)
	}

	for _, rel := range []string{"leaf", "dir/secret.txt", "hard", "fifo", "../outside/secret.txt"} {
		if f, err := openPluginFile(pluginDir, rel); err == nil {
			f.Close()
			t.Errorf("%q was opened; it reaches a file outside the plugin's folder", rel)
		}
	}
	for _, rel := range []string{"real/own.bin", "inner/own.bin"} {
		f, err := openPluginFile(pluginDir, rel)
		if err != nil {
			t.Errorf("%q, the plugin's own file, was refused: %v", rel, err)
			continue
		}
		f.Close()
	}

	// A plugin folder that is itself a link (a development install) still
	// serves its own files.
	link := filepath.Join(home, "linked")
	if err := os.Symlink(pluginDir, link); err != nil {
		t.Fatal(err)
	}
	if f, err := openPluginFile(link, "real/own.bin"); err != nil {
		t.Errorf("a linked plugin folder's own file was refused: %v", err)
	} else {
		f.Close()
	}

	// And nothing of the outside file reaches the artifact folder.
	t.Setenv("BRANCHKIT_DEV", "1")
	t.Setenv("BRANCHKIT_APP_SUPPORT", "")
	m := declaredModel{
		Ref: "evil/m", Plugin: "evil", PluginDir: pluginDir, Name: "m",
		Decl: ArtifactDeclaration{
			Parts:    []ArtifactPart{{Kind: "plugin_file", Path: "leaf", Dest: "out"}},
			Requires: []string{"out"},
		},
	}
	pluginRoot := filepath.Join(modelsDir(), "evil")
	if err := assembleModel(m, pluginRoot, filepath.Join(pluginRoot, "m"), "digest"); err == nil {
		t.Fatal("a symlinked plugin_file was assembled")
	}
	if fileExists(filepath.Join(pluginRoot, "m")) {
		t.Error("the artifact folder exists after a refused part")
	}
}
